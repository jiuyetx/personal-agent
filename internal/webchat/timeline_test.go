package webchat

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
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
		page.Items[0].Turn.Suggestions[0].Title == "列出可执行的下一步")
	selected := `{"message":"先做第一个","timeline":true,"choice":{"revision":1,"options":[1]}}`
	if response := request(h, "POST", "/v1/chat", selected, token); response.Code != 200 {
		t.Fatalf("%d %s", response.Code, response.Body)
	}
	if response := request(h, "POST", "/v1/chat", selected, token); response.Code != 409 {
		t.Fatal("selected twice", response.Code)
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
