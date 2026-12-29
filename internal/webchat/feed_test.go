package webchat

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"personal-agent/internal/chat"
)

func checkAgentFeed(t *testing.T, db *store) {
	ctx := t.Context()
	s := testServer(t, db, "")
	h := s.routes()
	owner := int64(8521)
	token, other := signIn(s, owner), signIn(s, owner+1)
	now := time.Now()
	action, conv := randomID(), randomID()
	payload, err := db.actionSeal(owner, action, actionPayload{Account: randomID()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.actionCreate(ctx, owner, action, "gmail_modify", "修改邮件", conv, payload); err != nil {
		t.Fatal(err)
	}
	task, err := s.createSchedule(ctx, db, owner, scheduleCreateBody{Kind: "prompt", When: "in 30m", Text: "更新报告", ConversationID: conv})
	if err != nil {
		t.Fatal(err)
	}
	row, _, err := db.scheduledGet(ctx, owner, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Commit and advance as one transaction; a recovered duplicate is stale.
	at := row.NextRunAt
	deliver := func(revision int64) error {
		return db.scheduledDeliver(ctx, owner, task.ID, conv, turn{Revision: revision, Question: "更新报告", Answer: "已完成"}, at, at, "done")
	}
	if err := deliver(1); err != nil {
		t.Fatal(err)
	}
	if err := deliver(2); !errors.Is(err, errConflict) {
		t.Fatal("duplicate delivery", err)
	}
	if history, err := db.history(ctx, owner, conv, 0); err != nil || len(history) != 1 {
		t.Fatal(history, err)
	}

	title := "快到期的目标"
	if _, err := s.createGoal(ctx, db, owner, goalCreateBody{Title: title, TargetDate: now.In(beijing).Format("2006-01-02")}); err != nil {
		t.Fatal(err)
	}
	moved, err := db.scheduledReschedule(ctx, owner, task.ID, "@daily 08:30", now.Add(time.Hour))
	if !errors.Is(err, errMissing) {
		t.Fatal("rescheduled completed task", moved, err)
	}
	task2, err := s.createSchedule(ctx, db, owner, scheduleCreateBody{Kind: "reminder", When: "in 1h", Text: "later"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.scheduledUpdate(ctx, owner, task2.ID, "pause"); err != nil {
		t.Fatal(err)
	}
	if moved, err = db.scheduledReschedule(ctx, owner, task2.ID, "@daily 08:30", now.Add(time.Hour)); err != nil || moved.Status != "paused" || moved.Spec != "@daily 08:30" {
		t.Fatal(moved, err)
	}

	load := func(cookie string) []feedItem {
		t.Helper()
		res := request(h, "GET", "/v1/feed", "", cookie)
		var cards []feedItem
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &cards) != nil {
			t.Fatal(res.Code, res.Body)
		}
		return cards
	}
	cards := load(token)
	if len(cards) != 3 || cards[0].Kind != "approval" || cards[1].Kind != "delivery" || cards[2].Kind != "suggestion" {
		t.Fatalf("unexpected cards: %+v", cards)
	}
	res := request(h, "POST", "/v1/feed", fmt.Sprintf(`{"id":%q}`, cards[1].ID), token)
	if res.Code != 200 || !load(token)[1].Read {
		t.Fatal(res.Code, res.Body)
	}
	if len(load(other)) != 0 {
		t.Fatal("cross-account feed content")
	}
	if got := request(h, "GET", "/v1/actions/"+action, "", other); got.Code != 404 {
		t.Fatal("cross-account approval preview", got.Code)
	}
	if got := request(h, "GET", "/v1/feed", "", ""); got.Code != 401 {
		t.Fatal("anonymous feed", got.Code)
	}

	var attempts sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		attempts.Go(func() { results <- db.actionTransition(ctx, owner, action, "pending", "executing", nil) })
	}
	attempts.Wait()
	close(results)
	success := 0
	for err := range results {
		if err == nil {
			success++
		} else if !errors.Is(err, errConflict) {
			t.Fatal(err)
		}
	}
	if success != 1 {
		t.Fatal("multiple external claims", success)
	}
	if err := db.actionTransition(ctx, owner, action, "pending", "cancelled", nil); !errors.Is(err, errConflict) {
		t.Fatal("cancelled a claimed write", err)
	}
	if err := db.actionTransition(ctx, owner, action, "executing", "uncertain", nil); err != nil {
		t.Fatal(err)
	}
	if err := db.actionTransition(ctx, owner, action, "pending", "executing", nil); !errors.Is(err, errConflict) {
		t.Fatal("replayed an uncertain write", err)
	}
}

func TestScheduledToolBoundary(t *testing.T) {
	s := &server{}
	tools := s.backgroundTools([]chat.Tool{
		{Name: "gmail_search", ReadOnly: true},
		{Name: "gmail_send"},
		{Name: "schedule_create"},
		{Name: "workflow_start"},
	}, scheduledExecution{}, 1001)
	if len(tools) != 1 || tools[0].Name != "gmail_search" {
		t.Fatalf("unexpected background tools: %+v", tools)
	}
}

func checkDelegatedChat(t *testing.T, db *store) {
	const owner = 8528
	const prompt = "后台做一份 Go 发布简报"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Model    string    `json:"model"`
			Messages []message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
			return
		}
		if input.Model != "synthetic" {
			t.Errorf("delegation used model %q", input.Model)
		}
		if input.Messages[len(input.Messages)-1].Role == "tool" {
			if !strings.Contains(input.Messages[len(input.Messages)-1].Content, "已在后台开始") {
				t.Error("model did not receive task receipt")
			}
			fmt.Fprint(w, `{"message":{"role":"assistant","content":"已委托后台简报。"},"done":true}`)
		} else {
			fmt.Fprint(w, `{"message":{"role":"assistant","content":"","tool_calls":[{"type":"function","function":{"name":"workflow_start","arguments":{"kind":"web_brief","page":"go-releases"}}}]},"done":true}`)
		}
	}))
	defer upstream.Close()
	s := testServer(t, db, upstream.URL)
	s.tools, s.fast = true, "fast-model"
	token := signIn(s, owner)
	res := request(s.routes(), "POST", "/v1/chat", fmt.Sprintf(`{"message":%q}`, prompt), token)
	if res.Code != 200 || !strings.Contains(res.Body.String(), "已委托后台简报") {
		t.Fatal(res.Code, res.Body)
	}
	runs, err := db.workflowList(t.Context(), owner)
	if err != nil || len(runs) != 1 {
		t.Fatal(runs, err)
	}

	original := workflowBrowser
	defer func() { workflowBrowser = original }()
	workflowBrowser = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		res := workflowTestResponse(r, 200, "<main><p>Go release fixture</p></main>")
		res.Header.Set("Content-Type", "text/html")
		return res, nil
	})}
	for range 5 {
		s.workflowTick(t.Context(), db)
	}
	res = request(s.routes(), "GET", "/v1/feed", "", token)
	var items []feedItem
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &items) != nil ||
		len(items) != 1 || items[0].Target != runs[0].ID || items[0].Kind != "workflow" {
		t.Fatal("background report was not delivered to the feed", res.Code, res.Body)
	}
	found := request(s.routes(), "GET", "/v1/workflows?q=release%20fixture", "", token)
	var matched []workflowListRow
	if found.Code != 200 || json.Unmarshal(found.Body.Bytes(), &matched) != nil || len(matched) != 1 || matched[0].ID != runs[0].ID {
		t.Fatal("workflow content search", found.Code, found.Body)
	}

}
