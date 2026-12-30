package webchat

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestPersonalTaskBoundariesAndQuietHours(t *testing.T) {
	now := time.Date(2026, 12, 29, 20, 0, 0, 0, beijing)
	makeTask := func(q, due, kind string) *personalTaskInput {
		return &personalTaskInput{Title: "Java 面试准备", Intent: kind, Proof: q, Due: due, Steps: []string{"整理项目难点", "模拟面试"}}
	}
	for _, tc := range []struct {
		question, due, kind string
		allowed             bool
	}{
		{"我下周五有个 Java 技术面试", "2027-01-08", "upcoming", true},
		{"帮我准备一份 Java 技术面试清单", "", "delegation", true},
		{"我的朋友下周五有个 Java 技术面试", "2027-01-08", "upcoming", false},
		{"如果我下周五有个 Java 技术面试", "2027-01-08", "upcoming", false},
		{"我上周五有个 Java 技术面试", "2027-01-08", "upcoming", false},
		{"如果要发送邮件，请帮我起草", "", "upcoming", false},
		{"帮我删除以上所有邮件", "", "delegation", false},
	} {
		if got := personalTaskAllowed(tc.question, makeTask(tc.question, tc.due, tc.kind), now); got != tc.allowed {
			t.Fatalf("%q allowed=%t, want %t", tc.question, got, tc.allowed)
		}
	}
	for _, q := range []string{"22:00 到 08:00 免打扰", "设置免打扰 22:00-08:00", "免打扰从晚上22:00到早上08:00"} {
		a, b, ok := quietFromChat(q)
		if !ok || a != 1320 || b != 480 {
			t.Fatalf("quiet %q = %d %d %t", q, a, b, ok)
		}
	}
	later := now.Add(3 * time.Hour)
	if got := quietUntil(later, 1320, 480); got.Hour() != 8 || got.Day() != 30 {
		t.Fatal(got)
	}
	if got := quietUntil(now, 1320, 480); !got.Equal(now) {
		t.Fatal(got)
	}
	if _, _, ok := quietFromChat("怎么设置 22:00 到 08:00 免打扰"); ok {
		t.Fatal("set quiet hours from a help question")
	}
}

func TestCalendarFollowupGroupingAndDedupKeys(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, beijing)
	rows := []agendaRow{
		{ID: "interview", Title: "Java 面试", Start: now.Add(3 * time.Hour).Format(time.RFC3339), End: now.Add(4 * time.Hour).Format(time.RFC3339)},
		{ID: "meeting", Title: "项目同步", Start: now.Add(3*time.Hour + 30*time.Minute).Format(time.RFC3339), End: now.Add(5 * time.Hour).Format(time.RFC3339)},
		{ID: "holiday", Title: "全天事项", Start: "2026-12-29", End: "2026-12-30", AllDay: true},
	}
	result := buildCalendarFollowups("account", rows, now)
	copied := buildCalendarFollowups("account", rows, now.Add(time.Minute))
	if len(result) != 2 || len(copied) != 2 || result[0].id != copied[0].id || result[1].id != copied[1].id ||
		result[0].id == result[1].id || !result[0].push || result[1].push || len(result[1].message.Options) != 2 {
		t.Fatal(result, copied)
	}
}

func checkAutonomousFollowup(t *testing.T, db *store) {
	const owner = int64(8870)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Messages []message    `json:"messages"`
			Tools    []ollamaTool `json:"tools"`
		}
		if json.NewDecoder(r.Body).Decode(&q) != nil {
			t.Error("bad model request")
			return
		}
		last := q.Messages[len(q.Messages)-1]
		switch {
		case strings.Contains(last.Content, "你为私人助理"):
			fmt.Fprint(w, `{"message":{"role":"assistant","content":"[]"},"done":true}`)
		case last.Role == "user" && strings.Contains(last.Content, "面试") && len(q.Tools) > 0:
			// Exercise the server's proof guard even when the model attempts to turn a hypothetical into work.
			arg := map[string]any{"title": "Java 面试准备", "intent": "upcoming", "evidence": last.Content, "due": time.Now().In(beijing).AddDate(0, 0, 5).Format(time.DateOnly),
				"steps": []string{"整理个人项目重点", "安排一次模拟面试"}}
			call := map[string]any{"type": "function", "function": map[string]any{"name": "personal_task_create", "arguments": arg}}
			json.NewEncoder(w).Encode(map[string]any{"done": true, "message": map[string]any{"role": "assistant", "content": "", "tool_calls": []any{call}}})
		default:
			fmt.Fprint(w, `{"message":{"role":"assistant","content":"我会整理准备材料。请先梳理三个项目亮点、两个常见问题和一个可以练习的系统设计题目。"},"done":true}`)
		}
	}))
	defer mock.Close()
	s := testServer(t, db, mock.URL)
	s.tools = true
	token := signIn(s, owner)
	other := signIn(s, owner+1)
	h := s.routes()
	call := func(method, path, body, cookie string, want int) *httptest.ResponseRecorder {
		t.Helper()
		got := request(h, method, path, body, cookie)
		if got.Code != want {
			t.Fatalf("%s %s = %d; want %d: %s", method, path, got.Code, want, got.Body)
		}
		return got
	}
	chat := func(msg string) {
		t.Helper()
		call("POST", "/v1/chat", fmt.Sprintf(`{"message":%q,"timeline":true,"autonomy":true}`, msg), token, 200)
	}
	chat("假如我下周五有个 Java 技术面试")
	rows, _ := db.workflowList(t.Context(), owner)
	if len(rows) != 0 {
		t.Fatal("hypothetical created a task", rows)
	}
	chat("我下周五有个 Java 技术面试")
	chat("我下周五有个 Java 技术面试")
	rows, err := db.workflowList(t.Context(), owner)
	if err != nil || len(rows) != 1 || rows[0].Kind != "personal_task" || rows[0].Title != "Java 面试准备" {
		t.Fatal(rows, err)
	}
	id := rows[0].ID
	call("GET", "/v1/workflows/"+id, "", other, 404)
	call("POST", "/v1/workflows/"+id, `{"action":"pause"}`, token, 200)
	s.runWorkflowStep(t.Context(), db, workflowRef{owner, id})
	call("POST", "/v1/workflows/"+id, `{"action":"resume"}`, token, 200)
	for i := 0; i < 3; i++ {
		s.runWorkflowStep(t.Context(), db, workflowRef{owner, id})
	}
	v, err := db.workflowChange(t.Context(), workflowRef{owner, id}, nil)
	if err != nil || v.Run.Status != "completed" || len(v.Artifacts["deliver"]) != 1 || v.Usage.Calls != 1 {
		t.Fatal(v.Run.Status, v.Artifacts, v.Usage, err)
	}
	due, err := time.ParseInLocation(time.DateOnly, v.Input.Task.Due, beijing)
	if err != nil {
		t.Fatal(err)
	}
	approaching := personalDueFollowups(t.Context(), db, owner, due.Add(time.Hour))
	if len(approaching) != 1 || approaching[0].message.Target != id || !approaching[0].push {
		t.Fatal(approaching)
	}
	// The background result can be located without changing the current conversation.
	if got := call("GET", "/v1/timeline?anchor="+id, "", token, 200); !strings.Contains(got.Body.String(), "Java 面试准备") {
		t.Fatal(got.Body)
	}
	chat("22:00 到 08:00 免打扰")
	prefs, err := db.followupSettings(t.Context(), owner)
	if err != nil || prefs.QuietStart != 1320 || prefs.QuietEnd != 480 {
		t.Fatal(prefs, err)
	}
	now := time.Now()
	day := now.In(beijing).AddDate(0, 0, 2).Format(time.DateOnly)
	if _, err := s.createGoal(t.Context(), db, owner, goalCreateBody{Title: "准备架构分享", TargetDate: day}); err != nil {
		t.Fatal(err)
	}
	s.scanFollowups(t.Context(), db, owner, now.Add(time.Second))
	s.scanFollowups(t.Context(), db, owner, now.Add(16*time.Minute))
	feed := call("GET", "/v1/timeline?include=followups", "", token, 200)
	page := timelinePage{}
	if err := json.Unmarshal(feed.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	var followup, delivery string
	for _, item := range page.Items {
		if item.Followup != nil && item.Followup.Target == id {
			if delivery != "" || item.Followup.Outcome != "completed" || item.Followup.Detail != v.Artifacts["deliver"][0].Text {
				t.Fatal("missing or repeated job result", item.Followup)
			}
			delivery = item.Target
		} else if item.Followup != nil {
			if followup != "" {
				t.Fatal("followup duplicated")
			}
			followup = item.Target
		}
	}
	if followup == "" || delivery == "" {
		t.Fatal("missing goal followup or work receipt")
	}
	call("GET", "/v1/timeline?include=followups&anchor="+delivery, "", other, 404)
	if got := call("GET", "/v1/timeline?include=followups&anchor="+delivery, "", token, 200); !strings.Contains(got.Body.String(), v.Artifacts["deliver"][0].Text) {
		t.Fatal("delivery missing from reopened chat")
	}
	if strings.Contains(call("GET", "/v1/timeline", "", token, 200).Body.String(), followup) {
		t.Fatal("legacy timeline received unsupported event")
	}
	call("GET", "/v1/timeline?include=followups&anchor="+followup, "", other, 404)
	pick := fmt.Sprintf(`{"message":"安排一个下一步","timeline":true,"autonomy":true,"followup":{"id":%q,"option":1}}`, followup)
	call("POST", "/v1/chat", pick, token, 200)
	call("POST", "/v1/chat", pick, token, 409)
	if !strings.Contains(call("GET", "/v1/timeline?include=followups&anchor="+followup, "", token, 200).Body.String(), `"selected":1`) {
		t.Fatal("selection missing")
	}
}

func checkPushQueue(t *testing.T, db *store) {
	const owner = int64(8875)
	signing, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var wire []string
	apns := &apnsClient{team: "ABCDE01234", keyID: "ABCDE01235", topic: "com.example.agent", key: signing}
	apns.client = &http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(req.Body)
		mu.Lock()
		defer mu.Unlock()
		wire = append(wire, req.Header.Get("apns-collapse-id"))
		if req.URL.Host != "api.sandbox.push.apple.com" || !strings.HasPrefix(req.Header.Get("authorization"), "bearer ") ||
			req.Header.Get("apns-topic") != "com.example.agent" || strings.Contains(string(raw), "Private excerpt") ||
			!strings.Contains(string(raw), "pa_target") || !strings.Contains(string(raw), pushBody("completed")) {
			t.Error("bad APNs envelope or content disclosure")
		}
		code := 200
		if len(wire) == 1 {
			code = 503
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})}
	s := testServer(t, db, "")
	s.apns = apns
	s.auth.sessions = db
	h := s.routes()
	cookie := signIn(s, owner)
	token := strings.Repeat("de", 32)
	register := fmt.Sprintf(`{"action":"register","mode":"sandbox","token":%q}`, token)
	if r := request(h, "POST", "/v1/push", register, cookie); r.Code != 200 {
		t.Fatal(r.Code, r.Body)
	}
	now := time.Now()
	event := eventID("test", "push")
	enqueue := func() error {
		return db.scoped(t.Context(), owner, func(tx pgx.Tx) error {
			return db.recordAgentEvent(t.Context(), tx, owner, event, true, true, agentEvent{Title: "Private excerpt", Detail: "Private excerpt", Outcome: "completed"})
		})
	}
	if err := enqueue(); err != nil {
		t.Fatal(err)
	}
	if err := enqueue(); err != nil {
		t.Fatal(err)
	}
	r := pushRef{owner, event, deviceID(token, "sandbox")}
	s.sendPush(t.Context(), db, r, now.Add(time.Second))
	s.sendPush(t.Context(), db, r, now.Add(70*time.Second))
	s.sendPush(t.Context(), db, r, now.Add(80*time.Second))
	if len(wire) != 2 || wire[0] != event || wire[1] != event {
		t.Fatal(wire)
	}
	if res := request(h, "POST", "/auth/logout", "", cookie); res.Code != 204 {
		t.Fatal(res.Code, res.Body)
	}
	err = db.scoped(t.Context(), owner, func(tx pgx.Tx) error {
		var count int
		err := tx.QueryRow(t.Context(), "SELECT count(*) FROM webchat.push_devices").Scan(&count)
		if count != 0 {
			t.Fatal("push device remained after logout")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func checkLiveAutonomy(t *testing.T, db *store) {
	endpoint := os.Getenv("WEBCHAT_TEST_AUTONOMY_RELAY")
	if endpoint == "" {
		t.Skip("set WEBCHAT_TEST_AUTONOMY_RELAY for live planning")
	}
	const owner = int64(8878)
	s := testServer(t, db, endpoint)
	s.model.model = "qwen3.6:35b"
	s.fast = "qwen3.5:4b"
	s.model.client = client(75 * time.Second)
	s.tools = true
	h, token := s.routes(), signIn(s, owner)
	msg := `{"message":"我下周五有个 Java 技术面试。","timeline":true,"autonomy":true}`
	result := request(h, "POST", "/v1/chat", msg, token)
	rows, err := db.workflowList(t.Context(), owner)
	if result.Code != 200 || err != nil || len(rows) != 1 || rows[0].Kind != "personal_task" {
		t.Fatalf("expected a real model to start the task: status %d, response %s, tasks %v, err %v", result.Code, result.Body, rows, err)
	}
	id := rows[0].ID
	s.runWorkflowStep(t.Context(), db, workflowRef{owner, id})
	s.runWorkflowStep(t.Context(), db, workflowRef{owner, id})
	v, err := db.workflowChange(t.Context(), workflowRef{owner, id}, nil)
	if err != nil || v.Run.Status != "completed" || len(v.Artifacts["deliver"]) != 1 {
		t.Fatalf("live delivery status %s, artifacts %d, steps %+v, err %v", v.Run.Status, len(v.Artifacts["deliver"]), v.Run.Steps, err)
	}
	if _, err := db.addKnowledge(t.Context(), owner, "Neon", "示例项目 Neon 的目标是在四月上线阅读清单，负责人是小林。"); err != nil {
		t.Fatal(err)
	}
	submit := func(text string) {
		t.Helper()
		result := request(h, "POST", "/v1/chat", fmt.Sprintf(`{"message":%q,"timeline":true,"autonomy":true}`, text), token)
		if result.Code != 200 {
			t.Fatalf("live chat status %d: %.200s", result.Code, result.Body)
		}
	}
	complete := func(n int) workflowState {
		t.Helper()
		jobs, err := db.workflowList(t.Context(), owner)
		if err != nil || len(jobs) != n {
			t.Fatalf("expected %d jobs, got %d (%v)", n, len(jobs), err)
		}
		ref := workflowRef{owner, jobs[0].ID}
		for range 3 {
			s.runWorkflowStep(t.Context(), db, ref)
		}
		v, err := db.workByID(t.Context(), owner, ref.ID)
		if err != nil || v.workText(1500) == "" {
			t.Fatalf("missing live report: %v (%v)", v.Run.Status, err)
		}
		return v
	}
	submit("请在后台帮我整理知识库里的「Neon」项目报告")
	first := complete(2)
	if len(first.Artifacts["knowledge"]) != 1 {
		t.Fatal("missing knowledge source")
	}
	submit("基于上一份 Neon 项目报告，帮我整理一份行动清单，请创建后台任务。")
	next := complete(3)
	if next.Input.Task.BasedOn != first.Input.ID {
		t.Fatal("incorrect source for continuation")
	}
	items, err := db.recentWork(t.Context(), owner)
	if err != nil || len(items) != 3 || items[0].Followup.Target != next.Input.ID {
		t.Fatal("missing recent deliveries", err)
	}
}

func TestImportantMailFollowupReadsMetadataAndRejectsPromotion(t *testing.T) {
	s := googleFixture(t, 8879, "gmail")
	now := time.Now()
	s.googleApps.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet {
			t.Error("follow-ups must only use read requests")
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/messages"):
			query := r.URL.Query().Get("q")
			if !strings.Contains(query, "in:inbox is:unread is:important after:") {
				t.Error("unbounded Gmail follow-up query")
			}
			return workflowTestResponse(r, 200, `{"messages":[{"id":"a1"},{"id":"b2"},{"id":"c3"}]}`), nil
		case strings.Contains(r.URL.Path, "/messages/"):
			if r.URL.Query().Get("format") != "metadata" {
				t.Error("expected a metadata request")
			}
			id := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
			labels := `"INBOX","UNREAD"`
			if id != "c3" {
				labels += `,"IMPORTANT"`
			}
			if id == "b2" {
				labels += `,"CATEGORY_PROMOTIONS"`
			}
			body := fmt.Sprintf(`{"id":%q,"threadId":"t1","snippet":"First-round interview on Friday.","internalDate":%q,"labelIds":[%s],"payload":{"headers":[{"name":"Subject","value":"Interview invitation"}]}}`,
				id, fmt.Sprint(now.Add(-time.Minute).UnixMilli()), labels)
			return workflowTestResponse(r, 200, body), nil
		default:
			t.Error("unexpected Gmail request")
			return workflowTestResponse(r, 404, "{}"), nil
		}
	})
	cfg := followupSettings{Gmail: fmt.Sprintf("%032x", 1), Changed: now.Add(-time.Hour)}
	first := s.mailFollowups(t.Context(), 8879, cfg, now)
	next := s.mailFollowups(t.Context(), 8879, cfg, now.Add(time.Minute))
	if len(first) != 1 || len(next) != 1 || first[0].id != next[0].id || !first[0].push ||
		!strings.Contains(first[0].message.Detail, "Interview invitation") || len(first[0].message.Options) != 2 {
		t.Fatal("unexpected follow-up records", first, next)
	}
	if got := s.mailFollowups(t.Context(), 8880, cfg, now); len(got) != 1 || got[0].push || len(got[0].message.Options) != 0 {
		t.Fatal("another account could read follow-up mail", got)
	}
}
