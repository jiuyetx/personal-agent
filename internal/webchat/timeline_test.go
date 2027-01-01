package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func checkTimeline(t *testing.T, db *store, admin *pgx.Conn) {
	ctx := t.Context()
	const owner = int64(9620)
	const count = 10003
	oldID := randomID()
	firstDate := time.Now().UTC().Add(-10 * 24 * time.Hour).Truncate(time.Microsecond)
	// Seed the pre-upgrade representation with no per-turn timestamps.
	if _, err := admin.Exec(ctx, "ALTER TABLE webchat.turns ALTER COLUMN timeline_at DROP NOT NULL"); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, admin, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO webchat.conversations(owner_id,id,revision,updated_at) VALUES($1,$2,$3,$4)", owner, oldID, count, firstDate); err != nil {
			return err
		}
		_, err := tx.CopyFrom(ctx, pgx.Identifier{"webchat", "turns"},
			[]string{"owner_id", "conversation_id", "revision", "payload", "timeline_at"},
			pgx.CopyFromSlice(count, func(i int) ([]any, error) {
				rev := int64(i + 1)
				question := "old question"
				if rev == 1 {
					question = "oldest unique phrase"
				}
				plain, err := json.Marshal(turn{Revision: rev, Question: question, Answer: "answer"})
				return []any{owner, oldID, rev, db.aead.Seal(nil, nil, plain, binding(owner, oldID, rev)), nil}, err
			}))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := ApplyMigrations(ctx, admin); err != nil {
		t.Fatal(err)
	}
	// Summary and interactive history read different windows of the same
	// encrypted turns. Verify the cutoffs inside the migrated conversation.
	for _, tc := range []struct{ after, through, first, count int64 }{
		{0, 60, 21, 40}, {48, 57, 49, 9}, {57, 57, 0, 0}, {10002, 10003, 10003, 1},
	} {
		got, err := db.contextBatch(ctx, owner, oldID, tc.after, tc.through)
		if err != nil || int64(len(got)) != tc.count {
			t.Fatalf("summary range %+v: got %d turns, %v", tc, len(got), err)
		}
		for i, turn := range got {
			if turn.Revision != tc.first+int64(i) || turn.Answer != "answer" {
				t.Fatalf("summary range %+v at %d: %+v", tc, i, turn)
			}
		}
	}
	if got, err := db.contextBatch(ctx, owner+1, oldID, 0, 60); err != nil || len(got) != 0 {
		t.Fatalf("summary crossed owners: %d, %v", len(got), err)
	}
	if got, err := db.history(ctx, owner, oldID, 51); err != nil || len(got) != 20 || got[0].Revision != 31 || got[19].Revision != 50 {
		t.Fatalf("history before 51: %+v, %v", got, err)
	}
	id := timelineConversation(owner)
	if err := db.appendTurn(ctx, owner, id, turn{Revision: 1, Question: "new question", Answer: "new answer"}); err != nil {
		t.Fatal(err)
	}
	s := testServer(t, db, "")
	h, token := s.routes(), signIn(s, owner)
	action := randomID()
	payload, err := db.actionSeal(owner, action, actionPayload{Account: randomID()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.actionCreate(ctx, owner, action, "gmail_modify", "查看邮件操作", id, payload); err != nil {
		t.Fatal(err)
	}
	workflowID := randomID()
	workflow, err := s.newWorkflow(ctx, db, owner, workflowInput{ID: workflowID, Kind: "web_brief", Page: "go-releases"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.workflowCreate(ctx, workflowRef{Owner: owner, ID: workflowID}, workflow); err != nil {
		t.Fatal(err)
	}
	read := func(path string) timelinePage {
		t.Helper()
		var result timelinePage
		res := request(h, "GET", path, "", token)
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &result) != nil {
			t.Fatalf("timeline %d %s", res.Code, res.Body)
		}
		return result
	}
	latest := read("/v1/timeline")
	if latest.Revision != 1 || latest.Conversation != id || !latest.More || len(latest.Items) != 30 ||
		latest.Items[29].Kind != "workflow" || latest.Items[28].Kind != "action" {
		t.Fatalf("latest timeline %+v", latest)
	}
	page := latest
	next := int64(count)
	for _, item := range page.Items[:27] {
		if !item.LegacyTime || item.At != firstDate.UnixMicro() {
			t.Fatal("missing legacy attribution", item)
		}
	}
	next -= 27
	for page.More {
		page = read("/v1/timeline?before=" + page.Before)
		for i := len(page.Items) - 1; i >= 0; i-- {
			item := page.Items[i]
			if item.Target != oldID || item.Turn.Revision != next {
				t.Fatalf("gap or duplicate at %d: %+v", next, item)
			}
			next--
		}
	}
	if next != 0 {
		t.Fatalf("oldest missing: %d", next)
	}
	found := read("/v1/timeline?anchor=" + oldID + "&revision=1")
	if !found.Items[0].LegacyTime || found.Focus != 1 || len(found.Items) != 1 {
		t.Fatalf("anchor %+v", found)
	}
	forward := read("/v1/timeline?after=" + found.After)
	if !forward.More || forward.Items[0].Turn.Revision != 2 {
		t.Fatalf("forward %+v", forward)
	}
	search := "/v1/timeline?q=" + url.QueryEscape("oldest unique phrase")
	for i := 0; ; i++ {
		res := request(h, "GET", search, "", token)
		var hits timelineSearchPage
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &hits) != nil || i > 23 {
			t.Fatal(res.Code, res.Body, i)
		}
		if len(hits.Hits) != 0 {
			if hits.Hits[0].Revision != 1 || hits.Hits[0].Conversation != oldID {
				t.Fatal(hits)
			}
			break
		}
		if hits.Before == "" {
			t.Fatal("search ended before oldest message")
		}
		search = "/v1/timeline?q=" + url.QueryEscape("oldest unique phrase") + "&before=" + hits.Before
	}
	other := signIn(s, owner+1)
	if res := request(h, "GET", "/v1/timeline?anchor="+oldID, "", other); res.Code != 404 {
		t.Fatal("cross-owner anchor", res.Code)
	}
	if res := request(h, "GET", "/v1/timeline", "", ""); res.Code != 401 {
		t.Fatal("anonymous timeline", res.Code)
	}
}

func checkTimelineChoices(t *testing.T, db *store) {
	var selectableCalls int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		text := "可以先梳理项目中的技术难点，结合你的职位要求分配复习时间。预计分为几个阶段，每一阶段可以做一个练习。"
		if strings.Contains(string(body), "你为私人助理") {
			if strings.Contains(string(body), `\"excluded\":`) {
				text = `[{"kind":"draft","title":"整理项目介绍"},{"kind":"explain","title":"解释常见考点"}]`
			} else {
				text = `[{"kind":"plan","title":"制定复习计划","reason":"先确定优先级"},{"kind":"practice","title":"模拟技术面试"},{"kind":"review","title":"梳理项目难点"}]`
			}
		} else if strings.Contains(string(body), "完成用户选择") {
			selectableCalls++
			if strings.Contains(string(body), `"tools"`) {
				t.Error("suggestion selection must never receive write tools")
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{"role": "assistant", "content": text}, "done": true})
	}))
	defer upstream.Close()
	s := testServer(t, db, upstream.URL)
	s.tools = true
	h := s.routes()
	const owner = int64(9720)
	token, otherDevice := signIn(s, owner), signIn(s, owner)
	call := func(method, path, body, cookie string, status int) []byte {
		t.Helper()
		r := request(h, method, path, body, cookie)
		if r.Code != status {
			t.Fatalf("%s %s: got %d, want %d, body %s", method, path, r.Code, status, r.Body)
		}
		return r.Body.Bytes()
	}
	chat := func(body string, status int) []byte {
		t.Helper()
		return call("POST", "/v1/chat", body, token, status)
	}
	chat(`{"message":"最近准备 Java 面试","timeline":true}`, 200)
	// Regular long-answer follow-up suggestions are generated asynchronously after commit.
	s.bgWG.Wait()
	var page timelinePage
	if err := json.Unmarshal(call("GET", "/v1/timeline", "", otherDevice, 200), &page); err != nil {
		t.Fatal(err)
	}
	id := timelineConversation(owner)
	if page.Conversation != id || page.Revision != 1 || len(page.Items) != 1 || len(page.Items[0].Turn.Suggestions) != 3 {
		t.Fatal(page)
	}
	chat(`{"message":"换一批建议","timeline":true,"choice":{"revision":1,"refresh":true}}`, 200)
	chat(`{"message":"选择第一项","timeline":true,"choice":{"revision":1,"options":[1]}}`, 409)
	chat(`{"message":"选择两项","timeline":true,"choice":{"revision":2,"options":[1,1]}}`, 400)
	selection := `{"message":"选择两项","timeline":true,"choice":{"revision":2,"options":[1,2]}}`
	chat(selection, 200)
	chat(selection, 409)
	if selectableCalls != 1 {
		t.Fatal("repeated selection executed", selectableCalls)
	}
	chat(`{"message":"第二个","timeline":true}`, 200)
	chat(`{"message":"前三个都做","timeline":true}`, 200)
	call("POST", "/v1/timeline", `{"revision":5}`, otherDevice, 200)
	chat(`{"message":"选择第一项","timeline":true,"choice":{"revision":5,"options":[1]}}`, 409)
	if err := json.Unmarshal(call("GET", "/v1/timeline", "", token, 200), &page); err != nil {
		t.Fatal(err)
	}
	if page.Revision != 5 || len(page.Items) != 5 || page.Items[2].Turn.Choice == nil ||
		page.Items[3].Turn.Choice.Options[0] != 2 || len(page.Items[4].Turn.Choice.Options) != 3 ||
		!page.Items[4].Turn.SuggestionsDismissed || selectableCalls != 3 {
		t.Fatalf("selection records %+v, model calls %d", page.Items, selectableCalls)
	}
	if page.Items[2].Turn.Question != "整理项目介绍、解释常见考点" || page.Items[3].Turn.Question != "第二个" {
		t.Fatal("tap should post the exact offered text and a typed choice should keep the user's wording")
	}
}

func checkTimelineLive(t *testing.T, db *store) {
	endpoint := os.Getenv("WEBCHAT_TEST_TIMELINE_RELAY")
	if endpoint == "" {
		t.Skip("set WEBCHAT_TEST_TIMELINE_RELAY for a live model round trip")
	}
	s := testServer(t, db, endpoint)
	s.model.model = "qwen3.6:35b"
	s.model.client = client(60 * time.Second)
	s.fast = "qwen3.5:4b"
	h := s.routes()
	token := signIn(s, 9820)
	question := `{"message":"我下个月准备 Java 后端面试。请先用三句话说说复习思路，最后留几个不同方向待我决定。","timeline":true}`
	if response := request(h, "POST", "/v1/chat", question, token); response.Code != 200 {
		t.Fatalf("%d %s", response.Code, response.Body)
	}
	var page timelinePage
	if err := json.Unmarshal(request(h, "GET", "/v1/timeline", "", token).Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || len(page.Items[0].Turn.Suggestions) < 2 {
		t.Fatalf("expected live suggestion choices: %+v", page)
	}
	t.Logf("Live suggestion count %d; used fallback: %v", len(page.Items[0].Turn.Suggestions),
		page.Items[0].Turn.Suggestions[0].Title == "按你推荐的方案，帮我列出具体步骤")
	selected := `{"message":"先做第一个","timeline":true,"choice":{"revision":1,"options":[1]}}`
	if response := request(h, "POST", "/v1/chat", selected, token); response.Code != 200 {
		t.Fatalf("%d %s", response.Code, response.Body)
	}
	if response := request(h, "POST", "/v1/chat", selected, token); response.Code != 409 {
		t.Fatal("selected twice", response.Code)
	}

	// Exercise the decision style with a separate account and synthetic data.
	token = signIn(s, 9821)
	question = `{"message":"短文从手机 App 的激励入口发可以拿奖励，网页版排版更方便。以后发短文用 App 还是网页？请用两句话给我建议。","timeline":true,"autonomy":true}`
	res := request(h, "POST", "/v1/chat", question, token)
	var advice chatResult
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &advice) != nil || len(advice.Suggestions) < 2 {
		t.Fatalf("expected two distinct replies, got %d: %s", res.Code, res.Body)
	}
	t.Logf("Live proposed replies: %+v", advice.Suggestions)
	if !coversAlternatives(advice.Suggestions, []string{"App", "网页"}) {
		t.Fatal("lost one of the two proposed routes")
	}
	res = request(h, "POST", "/v1/chat", `{"message":"第二项","timeline":true,"autonomy":true,"choice":{"revision":1,"options":[2]}}`, token)
	if res.Code != 200 {
		t.Fatalf("live pick: %d %s", res.Code, res.Body)
	}
	history, err := db.history(t.Context(), 9821, advice.ID, 0)
	if err != nil || len(history) != 2 || history[1].Question != advice.Suggestions[1].Title || history[1].Answer == "" {
		t.Fatal("live pick did not persist the proposed reply", err)
	}
	t.Logf("Reply after the selection: %s", clipRunes(history[1].Answer, 150))
}

func TestDecisionAlternatives(t *testing.T) {
	// An unavailable model must not turn a concrete choice into generic advice.
	short, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	options := (&timelineWrite{}).options(short, "你觉得选 Java 还是 Go 更好？", "各有优点。")
	if len(options) != 2 || !coversAlternatives(options, []string{"Java", "Go"}) {
		t.Fatal("missing timeout choices", options)
	}
	if !taskCandidate("请在后台帮我整理几个方案") || taskCandidate("帮我分析几种方案，供我选择") {
		t.Fatal("confused advice with delegation")
	}
	if coversAlternatives([]chatSuggestion{{Title: "比较 App 和网页"}, {Title: "再想一想"}}, []string{"App", "网页"}) {
		t.Fatal("comparison alone cannot stand in for both routes")
	}
	for question, want := range map[string]string{
		"以后发短文用 App 还是网页？请给我建议。": "[App 网页]",
		"这次选 Java 还是 Go 更好？":     "[Java Go]",
		"你觉得我选线上还是线下，哪个更合适？":     "[线上 线下]",
		"我还是想继续。":                "[]",
		"选小组还是个人还是放弃？":           "[]",
		"用 App 还是 app？":          "[]",
	} {
		if got := fmt.Sprint(explicitAlternatives(question)); got != want {
			t.Errorf("%q: got %s, want %s", question, got, want)
		}
	}
}

func TestSuggestionProtocol(t *testing.T) {
	for _, input := range []string{
		`[{"kind":"plan","title":"test"},{"kind":"send","title":"发邮件"}]`,
		`[{"kind":"plan","title":"test"},{"kind":"review","title":"test"}]`,
		`[{"kind":"plan","title":"test","tool":"send"},{"kind":"review","title":"look"}]`,
		`[{"kind":"plan","title":"test"},{"kind":"review","title":"look"}] extra`,
	} {
		if got := parseSuggestions(input); len(got) != 0 {
			t.Fatalf("accepted malformed suggestions: %+v", got)
		}
	}
	if got := typedSelection("先做第二个吧", 3); fmt.Sprint(got) != "[2]" {
		t.Fatal(got)
	}
	if got := typedSelection("前三个都做", 3); fmt.Sprint(got) != "[1 2 3]" {
		t.Fatal(got)
	}
}

func checkInlineChoices(t *testing.T, db *store) {
	const owner = int64(18951)
	const first = "我从 App 发，你帮我准备文案"
	const second = "先按原来的方式，帮我整理网页版文案"
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Messages []message
			Tools    []ollamaTool
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || len(in.Messages) == 0 {
			t.Error("bad request")
			return
		}
		last := in.Messages[len(in.Messages)-1].Content
		text := "我建议用 App。"
		switch {
		case strings.Contains(last, "你为私人助理"):
			if strings.Contains(last, `"choices_requested":true`) {
				text = fmt.Sprintf(`[{"kind":"decision","title":%q},{"kind":"decision","title":%q}]`, first, second)
			} else {
				text = "[]"
			}
		case strings.Contains(last, "完成用户选择"):
			if len(in.Tools) > 0 || !strings.Contains(last, second) || strings.Contains(last, "替换内容") {
				t.Error("choice lost source or gained tools")
			}
			text = "好的，下面是网页文案。"
		case strings.Contains(last, "判断当前用户"):
			t.Error("an advice request reached the task planner")
		default:
			for _, tool := range in.Tools {
				switch tool.Function.Name {
				case "personal_task_create", "workflow_start", "gmail_send", "schedule_create":
					t.Error("write enabled for advice")
				}
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"done": true, "message": map[string]string{"role": "assistant", "content": text}})
	}))
	defer mock.Close()
	s := testServer(t, db, mock.URL)
	s.tools = true
	h, cookie := s.routes(), signIn(s, owner)
	for _, timeline := range []bool{true, false} {
		var result chatResult
		res := request(h, "POST", "/v1/chat", fmt.Sprintf(`{"message":"帮我分析应该用 App 还是网页，给我建议","autonomy":true,"timeline":%t}`, timeline), cookie)
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &result) != nil || len(result.Suggestions) != 2 || result.Suggestions[1].Title != second {
			t.Fatalf("missing inline choice: %d %s", res.Code, res.Body)
		}
		if timeline != (result.ID == timelineConversation(owner)) {
			t.Fatal("wrong source conversation")
		}
		conv := ""
		if !timeline {
			conv = result.ID
		}
		pick := fmt.Sprintf(`{"message":"替换内容","conversation_id":%q,"autonomy":true,"timeline":%t,"choice":{"revision":1,"options":[2]}}`, conv, timeline)
		got := request(h, "POST", "/v1/chat", pick, cookie)
		var selected chatResult
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &selected) != nil || selected.Choice == nil || fmt.Sprint(selected.Choice.Options) != "[2]" {
			t.Fatal(got.Code, got.Body)
		}
		if duplicate := request(h, "POST", "/v1/chat", pick, cookie); duplicate.Code != 409 {
			t.Fatal("duplicate selection", duplicate.Code)
		}
		history, err := db.history(t.Context(), owner, result.ID, 0)
		if err != nil || len(history) != 2 || history[1].Question != second || history[1].Choice.Revision != 1 {
			t.Fatalf("missing selected text %+v %v", history, err)
		}
	}
}

func checkP0PostgresCASAndGreeting(t *testing.T, db *store) {
	ctx := t.Context()
	const owner = int64(19401)
	id := timelineConversation(owner)

	// 1) Greeting seeded on GET /v1/timeline stays visible, while first simple question routes to fast model.
	var seenModel string
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		seenModel = req.Model
		_ = json.NewEncoder(w).Encode(map[string]any{
			"message": map[string]string{"role": "assistant", "content": "好的"},
			"done":    true,
		})
	}))
	defer mock.Close()

	s := testServer(t, db, mock.URL)
	s.fast = "fast-pg-model"
	h, token := s.routes(), signIn(s, owner)

	var page timelinePage
	res := request(h, "GET", "/v1/timeline", "", token)
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &page) != nil || len(page.Items) != 1 || page.Items[0].Turn.Question != greetingQuestion {
		t.Fatalf("greeting not seeded on timeline: %d %s", res.Code, res.Body)
	}
	res = request(h, "POST", "/v1/chat", `{"message":"你好","timeline":true}`, token)
	if res.Code != 200 || seenModel != "fast-pg-model" {
		t.Fatalf("first simple question after greeting did not hit fast model: code=%d model=%q", res.Code, seenModel)
	}
	// Greeting remains visible on timeline after first real turn.
	res = request(h, "GET", "/v1/timeline", "", token)
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &page) != nil || len(page.Items) != 2 || page.Items[0].Turn.Question != greetingQuestion {
		t.Fatalf("greeting missing from timeline after chat: %d %+v", res.Code, page)
	}

	// 2) Postgres saveAsyncSuggestions CAS and contextNoteSaveMonotonic CAS preserve each other without schema changes.
	opts := []chatSuggestion{
		{Kind: "plan", Title: "整理下一步计划"},
		{Kind: "review", Title: "复盘当前进度"},
	}
	rev2FP := turnContentFingerprint("你好", "好的")
	// Revision mismatch (expected 1, current 2) must discard safely.
	if saved, err := db.saveAsyncSuggestions(ctx, owner, id, 1, turnContentFingerprint(greetingQuestion, greetingAnswer), opts); err != nil || saved {
		t.Fatalf("stale revision CAS should discard: saved=%v err=%v", saved, err)
	}
	// Matching revision (2) with mismatched content fingerprint must discard safely.
	if saved, err := db.saveAsyncSuggestions(ctx, owner, id, 2, turnContentFingerprint("别的问题", "别的回答"), opts); err != nil || saved {
		t.Fatalf("mismatched fingerprint should discard: saved=%v err=%v", saved, err)
	}
	// Matching revision (2) and fingerprint persists and surfaces through timeline, history and suggestionSource.
	if saved, err := db.saveAsyncSuggestions(ctx, owner, id, 2, rev2FP, opts); err != nil || !saved {
		t.Fatalf("matching revision CAS failed: saved=%v err=%v", saved, err)
	}
	// Duplicate save at same revision is idempotent (no-op).
	if saved, err := db.saveAsyncSuggestions(ctx, owner, id, 2, rev2FP, opts); err != nil || saved {
		t.Fatalf("duplicate revision save should be idempotent: saved=%v err=%v", saved, err)
	}
	// Monotonic summary save preserves pending suggestions and rejects lower/equal watermarks.
	if saved, err := db.contextNoteSaveMonotonic(ctx, owner, id, contextNote{Text: "摘要 A", Through: 10, InterestFiltered: true}); err != nil || !saved {
		t.Fatalf("monotonic summary save failed: saved=%v err=%v", saved, err)
	}
	if saved, err := db.contextNoteSaveMonotonic(ctx, owner, id, contextNote{Text: "过期摘要", Through: 8, InterestFiltered: true}); err != nil || saved {
		t.Fatalf("stale watermark should be rejected: saved=%v err=%v", saved, err)
	}
	src, err := db.suggestionSource(ctx, owner, id, 2)
	if err != nil || len(src.Suggestions) != 2 || src.Suggestions[0].Title != "整理下一步计划" {
		t.Fatalf("async suggestions not preserved across monotonic summary write: %+v %v", src, err)
	}
	note, err := db.contextNoteLoad(ctx, owner, id)
	if err != nil || note.Through != 10 || note.Text != "摘要 A" {
		t.Fatalf("summary lost after suggestion check: %+v %v", note, err)
	}
	// Dismissing turn 2 hides async suggestions cleanly.
	if err := db.dismissSuggestions(ctx, owner, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := db.suggestionSource(ctx, owner, id, 2); err == nil {
		t.Fatal("dismissed async suggestions remained selectable")
	}

	// 3) [M2 + P1] Deleting and recreating the deterministic timeline conversation resets
	//    stale context_notes AND rejects an in-flight async suggestion from the deleted
	//    session whose expectedRevision collides with the recreated revision 1!
	staleRev1FP := turnContentFingerprint(greetingQuestion, greetingAnswer)
	staleOpts := []chatSuggestion{
		{Kind: "plan", Title: "旧会话的过期建议 A"},
		{Kind: "review", Title: "旧会话的过期建议 B"},
	}
	if err := db.remove(ctx, owner, id); err != nil {
		t.Fatalf("remove timeline conversation: %v", err)
	}
	// Saving summary on deleted conversation must be a no-op (no orphan row).
	if saved, err := db.contextNoteSaveMonotonic(ctx, owner, id, contextNote{Text: "孤儿摘要", Through: 20, InterestFiltered: true}); err != nil || saved {
		t.Fatalf("deleted conversation should reject summary save: saved=%v err=%v", saved, err)
	}
	const recreatedQ = "重启后的第一句"
	const recreatedA = "这是重建时间线后的回答"
	if err := db.appendTurn(ctx, owner, id, turn{Revision: 1, Question: recreatedQ, Answer: recreatedA}); err != nil {
		t.Fatalf("recreate timeline conversation: %v", err)
	}
	resetNote, err := db.contextNoteLoad(ctx, owner, id)
	if err != nil || resetNote.Through != 0 || resetNote.Text != "" || resetNote.SuggestionsRevision != 0 {
		t.Fatalf("stale context_notes not cleared on recreate: %+v err=%v", resetNote, err)
	}
	// Stale in-flight suggestion from deleted timeline session at revision 1 MUST be rejected!
	if saved, err := db.saveAsyncSuggestions(ctx, owner, id, 1, staleRev1FP, staleOpts); err != nil || saved {
		t.Fatalf("stale suggestion from deleted session crossed into recreated rev 1: saved=%v err=%v", saved, err)
	}
	if _, err := db.suggestionSource(ctx, owner, id, 1); !errors.Is(err, errMissing) {
		t.Fatalf("stale suggestions should not be selectable after delete+recreate: %v", err)
	}
	// Fresh suggestion matching recreated revision 1 content fingerprint persists cleanly.
	recreatedFP := turnContentFingerprint(recreatedQ, recreatedA)
	if saved, err := db.saveAsyncSuggestions(ctx, owner, id, 1, recreatedFP, opts); err != nil || !saved {
		t.Fatalf("recreated timeline rev 1 async suggestions were suppressed: saved=%v err=%v", saved, err)
	}

	// 4) [B1] Truly concurrent first-time inserts into webchat.context_notes from
	//    saveAsyncSuggestions and contextNoteSaveMonotonic on separate PG connections
	//    must serialize via webchat.conversations FOR UPDATE without losing either payload.
	for i := 0; i < 8; i++ {
		conv := randomID()
		if err := db.appendTurn(ctx, owner, conv, turn{Revision: 1, Question: "q", Answer: "a"}); err != nil {
			t.Fatal(err)
		}
		convFP := turnContentFingerprint("q", "a")
		start := make(chan struct{})
		var wg sync.WaitGroup
		var suggSaved, sumSaved bool
		var suggErr, sumErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			suggSaved, suggErr = db.saveAsyncSuggestions(ctx, owner, conv, 1, convFP, opts)
		}()
		go func() {
			defer wg.Done()
			<-start
			sumSaved, sumErr = db.contextNoteSaveMonotonic(ctx, owner, conv, contextNote{
				Text: "并发摘要内容", Through: 5, InterestFiltered: true,
			})
		}()
		close(start)
		wg.Wait()
		if suggErr != nil || !suggSaved || sumErr != nil || !sumSaved {
			t.Fatalf("iter %d: concurrent first insert failed: sugg=(%v,%v) sum=(%v,%v)", i, suggSaved, suggErr, sumSaved, sumErr)
		}
		gotNote, err := db.contextNoteLoad(ctx, owner, conv)
		if err != nil || gotNote.Text != "并发摘要内容" || gotNote.Through != 5 ||
			gotNote.SuggestionsRevision != 1 || len(gotNote.PendingSuggestions) != 2 {
			t.Fatalf("iter %d: lost update in concurrent first insert: %+v err=%v", i, gotNote, err)
		}
		gotSrc, err := db.suggestionSource(ctx, owner, conv, 1)
		if err != nil || len(gotSrc.Suggestions) != 2 {
			t.Fatalf("iter %d: suggestionSource lost after concurrent first insert: %+v err=%v", i, gotSrc, err)
		}
	}

	// 5) [B2] Schedule capability denial questions ("关闭 App 后你还能给我发消息吗？" /
	//    "你能自己在后台跑任务吗？") must buffer and run correctScheduleDenial on
	//    real PostgreSQL without leaking false denials over SSE!
	for _, q := range []string{"关闭 App 后你还能给我发消息吗？", "你能自己在后台跑任务吗？"} {
		denialModel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Stream bool `json:"stream"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Stream {
				t.Errorf("schedule denial intent %q must buffer (stream=false)", q)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"message": map[string]string{
					"role":    "assistant",
					"content": "抱歉，我无法在后台自动运行定时任务，也不能在关闭 App 后主动发消息给你。",
				},
				"done": true,
			})
		}))
		ds := testServer(t, db, denialModel.URL)
		ds.tools = true
		dh, dtok := ds.routes(), signIn(ds, owner+55)
		sw := httptest.NewRecorder()
		dh.ServeHTTP(sw, streamRequest(testOrigin, dtok, fmt.Sprintf(`{"message":%q}`, q)))
		denialModel.Close()
		if sw.Code != 200 {
			t.Fatalf("denial guard SSE failed for %q: %d %s", q, sw.Code, sw.Body)
		}
		if strings.Contains(sw.Body.String(), "我无法在后台") || !strings.Contains(sw.Body.String(), "纠正一下：系统支持服务器端后台定时任务") {
			t.Fatalf("correctScheduleDenial bypassed or leaked false denial for %q: %s", q, sw.Body)
		}
	}
	// Even on a generic question that streams a safe intro first, a trailing false
	// schedule denial line must be withheld and corrected by correctScheduleDenial.
	genericDenialModel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"这是一段超过四十个字的普通说明内容，用来确认前面的安全介绍可以先流式展示给用户阅读。\n"},"done":false}`)
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"不过我无法在后台自动运行定时任务，也不能主动发消息。"},"done":true}`)
	}))
	defer genericDenialModel.Close()
	gds := testServer(t, db, genericDenialModel.URL)
	gds.tools = true
	gdh, gdtok := gds.routes(), signIn(gds, owner+56)
	gsw := httptest.NewRecorder()
	gdh.ServeHTTP(gsw, streamRequest(testOrigin, gdtok, `{"message":"帮我整理一下这份方案的整体思路"}`))
	if gsw.Code != 200 {
		t.Fatalf("generic denial guard SSE failed: %d %s", gsw.Code, gsw.Body)
	}
	if strings.Contains(gsw.Body.String(), "我无法在后台") || !strings.Contains(gsw.Body.String(), "纠正一下：系统支持服务器端后台定时任务") {
		t.Fatalf("correctScheduleDenial bypassed on streamed generic turn: %s", gsw.Body)
	}
}
