package webchat

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"personal-agent/internal/notify"
)

func TestWorkDelegationRequiresCurrentIntent(t *testing.T) {
	for _, q := range []string{
		"给我举例说明如何创建一个任务整理文件", "不要创建任务帮我整理资料", "后台任务能分析报告吗？",
		"Do not create a job to draft the report", "How can I create a job to prepare a report?",
		"Create a job to send an email", "基于上次的报告，帮我发送邮件", "上次的报告做好了吗？",
	} {
		if delegatedJob(q) != nil {
			t.Errorf("unexpected fallback for %q", q)
		}
	}
	for _, q := range []string{"在后台帮我整理知识库里的「Neon」报告", "Create a job to organize my interview notes", "Prepare a draft in the background"} {
		if !taskCandidate(q) || delegatedJob(q) == nil {
			t.Errorf("missed %q", q)
		}
	}
	for _, q := range []string{"根据上次的报告帮我整理一份清单", "Based on the last result, draft a checklist"} {
		if !continueWorkRequested(q) || taskCandidate(q) {
			t.Errorf("did not require a specific prior result for %q", q)
		}
	}
}

func checkWorkDelivery(t *testing.T, db *store) {
	const owner int64 = 18877
	const continuation = "基于上一份报告，帮我整理一份行动清单"
	ctx := t.Context()
	oldOwner := db.barkOwner
	db.barkOwner = owner
	defer func() { db.barkOwner = oldOwner }()
	if _, err := db.addKnowledge(ctx, owner, "Neon", "Private record 123"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.addKnowledge(ctx, owner+1, "Neon", "Unrelated tenant"); err != nil {
		t.Fatal(err)
	}
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Messages []message
			Tools    []ollamaTool
		}
		if json.NewDecoder(r.Body).Decode(&q) != nil || len(q.Messages) == 0 {
			t.Error("invalid request")
			return
		}
		last := q.Messages[len(q.Messages)-1]
		answer := "已处理。"
		switch {
		case strings.Contains(last.Content, "判断当前用户"):
			answer = "null"
		case strings.Contains(last.Content, "你为私人助理"):
			answer = "[]"
		case strings.Contains(last.Content, "根据用户委托"):
			if len(q.Tools) > 0 || strings.Contains(last.Content, "Unrelated tenant") {
				t.Error("unexpected tool or foreign document")
			}
			switch {
			case strings.Contains(last.Content, "Private record 123"):
				answer = "Private Neon result 456"
			case strings.Contains(last.Content, "Private Neon result 456"):
				answer = "Checklist 789"
			default:
				t.Errorf("source missing: %.350s", last.Content)
			}
		case last.Content == "查找上次的 Neon 任务，工作结果是什么？":
			found := false
			for _, tool := range q.Tools {
				switch tool.Function.Name {
				case "work_result":
					found = true
				case "personal_task_create", "workflow_start", "work_continue", "personal_task_control", "schedule_create":
					t.Error("write tool offered alongside untrusted job output", tool.Function.Name)
				}
			}
			if !found {
				t.Error("missing work result tool")
			}
		case last.Content == continuation:
			if len(q.Tools) != 3 {
				t.Errorf("unsafe continuation tools: %d", len(q.Tools))
			}
			fmt.Fprint(w, `{"done":true,"message":{"role":"assistant","content":"","tool_calls":[{"type":"function","function":{"name":"work_search","arguments":{"query":"Neon"}}}]}}`)
			return
		case last.ToolName == "work_search":
			var id string
			for _, field := range strings.Fields(last.Content) {
				if validID.MatchString(field) {
					id = field
					break
				}
			}
			if id == "" {
				t.Errorf("missing job ID in %.200s", last.Content)
			}
			fmt.Fprintf(w, `{"done":true,"message":{"role":"assistant","content":"","tool_calls":[{"type":"function","function":{"name":"work_continue","arguments":{"id":%q}}}]}}`, id)
			return
		}
		fmt.Fprintf(w, `{"done":true,"message":{"role":"assistant","content":%q}}`, answer)
	}))
	defer mock.Close()
	s := testServer(t, db, mock.URL)
	ch := make(chan notify.Notice, 12)
	s.tools, s.barkOwner, s.notifier = true, owner, &fakeNotifier{ch: ch}
	h, token := s.routes(), signIn(s, owner)
	chat := func(text string) {
		t.Helper()
		res := request(h, "POST", "/v1/chat", fmt.Sprintf(`{"message":%q,"timeline":true,"autonomy":true}`, text), token)
		if res.Code != 200 {
			t.Fatalf("chat %s: %d %.300s", text, res.Code, res.Body)
		}
	}
	latest := func(count int) string {
		t.Helper()
		rows, err := db.workflowList(ctx, owner)
		if err != nil || len(rows) != count {
			t.Fatalf("want %d tasks, got %+v, %v", count, rows, err)
		}
		return rows[0].ID
	}
	finish := func(id, expected string) {
		t.Helper()
		for range 4 {
			s.runWorkflowStep(ctx, db, workflowRef{owner, id})
		}
		v, err := db.workByID(ctx, owner, id)
		if err != nil || string(v.Run.Status) != expected {
			t.Fatalf("job %s: %+v %v", id, v.Run, err)
		}
	}
	receipt := func(id, state, detail string) string {
		t.Helper()
		res := request(h, "GET", "/v1/timeline?include=followups", "", token)
		var page timelinePage
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &page) != nil {
			t.Fatal(res.Code, res.Body)
		}
		var key string
		for _, row := range page.Items {
			if f := row.Followup; f != nil && f.Target == id {
				if key != "" || f.Outcome != state || !strings.Contains(f.Detail, detail) {
					t.Fatalf("unexpected or duplicate receipt: %+v", f)
				}
				key = row.Target
			}
		}
		if key == "" {
			t.Fatalf("missing receipt for %s", id)
		}
		return key
	}
	chat("请在后台帮我整理知识库里的「Neon」报告")
	id := latest(1)
	finish(id, "completed")
	event := receipt(id, "completed", "Private Neon result 456")
	setQuiet := func(a, b int) {
		if err := db.scoped(ctx, owner, func(tx pgx.Tx) error { return setQuietTx(ctx, tx, owner, a, b) }); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().In(beijing)
	minute := now.Hour()*60 + now.Minute()
	setQuiet((minute+1435)%1440, (minute+5)%1440)
	s.barkTick(ctx, db)
	if len(ch) != 0 {
		t.Fatal("quiet hours ignored")
	}
	setQuiet(-1, -1)
	s.barkTick(ctx, db)
	s.barkTick(ctx, db)
	if len(ch) != 1 {
		t.Fatalf("want 1 private alert; got %d", len(ch))
	}
	if n := <-ch; n.URL != conversationURL(event) || n.Body != pushBody("completed") || strings.Contains(fmt.Sprint(n), "Neon") {
		t.Fatal(n)
	}
	tools := s.workTools(db, owner, timelineConversation(owner), continuation, &timelineWrite{autonomy: true})
	args := fmt.Sprintf(`{"id":%q}`, id)
	if !strings.Contains(runTool(t, tools, "work_search", `{"query":"result 456"}`), id) || !strings.Contains(runTool(t, tools, "work_result", args), "result 456") {
		t.Fatal("search or result failed")
	}
	other := s.workTools(db, owner+1, timelineConversation(owner+1), continuation, &timelineWrite{autonomy: true})
	for _, name := range []string{"work_result", "work_continue"} {
		if _, err := toolByName(t, other, name).Run(ctx, json.RawMessage(args)); err == nil {
			t.Fatal("cross-tenant access", name)
		}
	}
	chat("查找上次的 Neon 任务，工作结果是什么？")
	chat(continuation)
	next := latest(2)
	if !strings.Contains(runTool(t, tools, "work_continue", args), "已有") {
		t.Fatal("duplicate not recognized")
	}
	latest(2)
	finish(next, "completed")
	receipt(next, "completed", "Checklist 789")
	chat("请在后台帮我整理知识库里的「MissingXYZ」报告")
	missing := latest(3)
	finish(missing, "failed")
	receipt(missing, "failed", "没有找到")
	action := randomID()
	payload, err := db.actionSeal(owner, action, actionPayload{Account: randomID()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.actionCreate(ctx, owner, action, "gmail_modify", "邮件标记", timelineConversation(owner), payload); err != nil {
		t.Fatal(err)
	}
	if err := db.actionTransition(ctx, owner, action, "pending", "executing", nil); err != nil {
		t.Fatal(err)
	}
	if err := db.actionTransition(ctx, owner, action, "executing", "uncertain", nil); err != nil {
		t.Fatal(err)
	}
	receipt(action, "uncertain", "避免重复执行")
	// The web client opts in while keeping its existing separate threads.
	reply := request(h, "POST", "/v1/chat", `{"message":"Create a job to draft a speech about libraries","autonomy":true}`, token)
	var thread chatResult
	if reply.Code != 200 || json.Unmarshal(reply.Body.Bytes(), &thread) != nil || thread.ID == timelineConversation(owner) || thread.Revision != 1 {
		t.Fatal(reply.Code, reply.Body)
	}
	latest(4)
	reply = request(h, "POST", "/v1/chat", fmt.Sprintf(`{"message":"Hello","autonomy":true,"conversation_id":%q}`, randomID()), token)
	if reply.Code != 404 {
		t.Fatal("unknown thread should stay missing", reply.Code)
	}
	if err := db.scoped(ctx, owner, func(tx pgx.Tx) error {
		if err := db.appendTurnTx(ctx, tx, owner, thread.ID, turn{Revision: 2, Automatic: true, Question: "定时交付", Answer: "Scheduled answer 890"}); err != nil {
			return err
		}
		return db.recordAgentEvent(ctx, tx, owner, eventID("scheduled", thread.ID), false, true, agentEvent{Outcome: "completed", Target: thread.ID, TargetKind: "turn", Revision: 2})
	}); err != nil {
		t.Fatal(err)
	}
	inbox := func(cookie string) string {
		res := request(h, "GET", "/v1/timeline?include=work", "", cookie)
		if res.Code != 200 {
			t.Fatal(res.Code, res.Body)
		}
		return res.Body.String()
	}
	if got := inbox(token); !strings.Contains(got, "Checklist 789") || !strings.Contains(got, "Scheduled answer 890") || strings.Contains(got, "Private record 123") {
		t.Fatal("incorrect web delivery")
	}
	if got := inbox(signIn(s, owner+1)); strings.TrimSpace(got) != "[]" {
		t.Fatal("web deliveries leaked to another user")
	}
	if err := db.remove(ctx, owner, thread.ID); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(inbox(token), "Scheduled answer 890") {
		t.Fatal("deleted turn still in web updates")
	}
}
