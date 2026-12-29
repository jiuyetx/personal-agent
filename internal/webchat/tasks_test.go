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
	"personal-agent/internal/policy"
)

func TestWebTaskPolicyAndExecution(t *testing.T) {
	for _, test := range []struct {
		tool     string
		mode     policy.Mode
		approved bool
		effect   policy.Effect
	}{
		{exportTool, policy.Off, true, policy.Deny},
		{checklistTool, policy.On, true, policy.Deny},
		{exportTool, policy.Ask, false, policy.RequireApproval},
		{exportTool, policy.Ask, true, policy.Allow},
		{"google.gmail.send", policy.Ask, true, policy.Deny},
		{"search_notes", policy.On, true, policy.Deny},
		{"private-text", policy.Ask, true, policy.Deny},
	} {
		tr := &trace{Start: time.Now()}
		if tr.decide(t.Context(), 31415926, test.tool, test.mode, test.approved) != test.effect || len(tr.Decisions) != 1 {
			t.Fatal(test)
		}
		data, _ := json.Marshal(tr)
		if strings.Contains(string(data), "private-text") || strings.Contains(string(data), "31415926") {
			t.Fatal("policy leaked identifiers")
		}
	}
	tr := &trace{Start: time.Now()}
	v := []turn{{Revision: 1, Question: "secret", Answer: "- first\n2. second\n正文\n- [x] done\n~~~yaml\n- code\n~~~\n- [ ] third"}}
	if out, ok := executeTask(t.Context(), tr, 1, task{Tool: checklistTool, Attempts: 1}, v); !ok || out != "- [ ] first\n- [ ] second\n- [ ] third\n" {
		t.Fatal(out)
	}
	if len(tr.Events) != 4 || len(tr.Spans) != 2 {
		t.Fatal("missing execution metadata")
	}
	tr = &trace{Start: time.Now()}
	if out, ok := executeTask(t.Context(), tr, 1, task{Tool: exportTool, Attempts: 2}, []turn{{Revision: 1, Question: "secret", Answer: strings.Repeat("x", 256<<10)}}); ok || out != "" {
		t.Fatal("oversized result published")
	}
	raw, _ := json.Marshal(tr)
	for _, expect := range []string{`"kind":"retry"`, `"kind":"compensate"`, `"kind":"compensated"`, `"stage":"task.verify"`} {
		if !strings.Contains(string(raw), expect) {
			t.Fatal("missing event", expect)
		}
	}
	if strings.Contains(string(raw), "secret") {
		t.Fatal("private trace")
	}
}

func taskHTTP(h http.Handler, token, binding, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, testOrigin+path, strings.NewReader(body))
	r.Header.Set("Origin", testOrigin)
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	if binding == "" {
		binding = sessionTag(r)
	}
	r.Header.Set("X-Webchat-Session", binding)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func testTaskIsolation(t *testing.T, db *store, admin *pgx.Conn) {
	ctx := t.Context()
	s := testServer(t, db, "")
	s.operatorID = 3001
	h := s.routes()
	a, b := signIn(s, 3001), signIn(s, 3002)
	id := randomID()
	if err := db.appendTurn(ctx, 3001, id, turn{Revision: 1, Question: "sensitive-question", Answer: "private-answer"}); err != nil {
		t.Fatal(err)
	}
	const base = "/v1/tasks"
	const grants = "/v1/grants"
	call := func(token, method, path, body string, want int) string {
		t.Helper()
		res := taskHTTP(h, token, "", method, path, body)
		if res.Code != want {
			t.Fatalf("%s %s status %d expected %d", method, path, res.Code, want)
		}
		return res.Body.String()
	}
	if request(h, "GET", base, "", a).Code != 401 || taskHTTP(h, a, "wrong", "POST", grants, "{}").Code != 401 {
		t.Fatal("missing session binding")
	}
	newBody := fmt.Sprintf(`{"tool":"conversation.export","conversation_id":"%s","revision":1}`, id)
	enable := `{"tool":"conversation.export","enabled":true}`
	disable := `{"tool":"conversation.export","enabled":false}`
	call(a, "POST", base, newBody, 403)
	call(a, "POST", grants, `{"tool":"search_notes","enabled":true}`, 400)
	call(a, "POST", grants, `{"tool":"conversation.export","enabled":true,"owner_id":3002}`, 400)
	call(a, "POST", grants, enable, 200)
	call(b, "POST", base, newBody, 403)
	call(b, "POST", grants, enable, 200)
	call(b, "POST", base, newBody, 404)
	var x task
	create := func(body string) task {
		t.Helper()
		var v task
		if json.Unmarshal([]byte(call(a, "POST", base, body, 200)), &v) != nil || v.Status != "pending" || !validID.MatchString(v.ID) {
			t.Fatal("request not pending")
		}
		return v
	}
	x = create(newBody)
	if create(newBody).ID != x.ID {
		t.Fatal("duplicate pending task")
	}
	path := base + "/" + x.ID
	approve := `{"action":"approve","attempts":0}`
	call(b, "POST", path, approve, 404)
	call(b, "DELETE", path, "", 404)
	call(b, "GET", path, "", 404)
	if strings.Contains(call(b, "GET", base, "", 200), x.ID) {
		t.Fatal("foreign task listed")
	}
	if err := db.scoped(ctx, 3002, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM webchat.tasks").Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			return fmt.Errorf("RLS exposed foreign tasks")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	call(a, "POST", grants, disable, 200)
	call(a, "POST", grants, enable, 200)
	call(a, "POST", path, approve, 409)
	x = create(newBody)
	path = base + "/" + x.ID
	ch := make(chan int, 2)
	for range 2 {
		go func() { ch <- taskHTTP(h, a, "", "POST", path, approve).Code }()
	}
	if c, d := <-ch, <-ch; !(c == 200 && d == 409 || d == 200 && c == 409) {
		t.Fatalf("double approval %d %d", c, d)
	}
	var complete task
	if json.Unmarshal([]byte(call(a, "GET", path, "", 200)), &complete) != nil || complete.Status != "completed" || !strings.Contains(complete.Result, "sensitive-question") || complete.Attempts != 1 {
		t.Fatal("result unavailable")
	}
	if strings.Contains(call(a, "GET", base, "", 200), "sensitive-question") {
		t.Fatal("result in list")
	}
	var payload []byte
	if err := admin.QueryRow(ctx, `SELECT result FROM webchat.tasks WHERE owner_id=3001 AND id=$1`, x.ID).Scan(&payload); err != nil || strings.Contains(string(payload), "sensitive-question") {
		t.Fatal("result stored as plaintext", err)
	}
	if _, err := db.aead.Open(nil, nil, payload, taskBinding(3002, x)); err == nil {
		t.Fatal("result decryptable with another owner")
	}
	view := request(h, "GET", "/v1/traces?id="+complete.TraceID, "", a).Body.String()
	for _, want := range []string{"policy_decisions", "approved", "task_events", "task.render", "task.verify"} {
		if !strings.Contains(view, want) {
			t.Fatal("missing", want)
		}
	}
	for _, private := range []string{id, x.ID, "sensitive-question", "private-answer", a, b} {
		if strings.Contains(view, private) {
			t.Fatal("trace contains private task fields")
		}
	}
	call(a, "DELETE", path, "", 200)
	call(a, "GET", path, "", 404)
	call(a, "POST", grants, `{"tool":"conversation.checklist","enabled":true}`, 200)
	x = create(strings.Replace(newBody, "export", "checklist", 1))
	path = base + "/" + x.ID
	if !strings.Contains(call(a, "POST", path, approve, 200), `"status":"failed"`) {
		t.Fatal("empty list should fail")
	}
	retry := `{"action":"retry","attempts":1}`
	var failed task
	if json.Unmarshal([]byte(call(a, "POST", path, retry, 200)), &failed) != nil || failed.Attempts != 2 {
		t.Fatal("retry not recorded")
	}
	call(a, "POST", path, retry, 409)
	view = request(h, "GET", "/v1/traces?id="+failed.TraceID, "", a).Body.String()
	for _, want := range []string{"retry", "compensated", "task.compensate"} {
		if !strings.Contains(view, want) {
			t.Fatal("missing", want)
		}
	}
	call(a, "POST", path, `{"action":"cancel","attempts":2}`, 200)
	x = create(newBody)
	call(a, "POST", base+"/"+x.ID, `{"action":"reject","attempts":0}`, 200)
	call(a, "POST", base+"/"+x.ID, approve, 409)
	x = create(newBody)
	if _, err := admin.Exec(ctx, "UPDATE webchat.tasks SET expires_at=now()-interval '1 hour' WHERE id=$1", x.ID); err != nil {
		t.Fatal(err)
	}
	call(a, "POST", base+"/"+x.ID, approve, 409)
	x = create(newBody)
	if err := db.appendTurn(ctx, 3001, id, turn{Revision: 2, Question: "changed", Answer: "changed"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(call(a, "POST", base+"/"+x.ID, approve, 200), `"status":"stale"`) {
		t.Fatal("approved changed content")
	}
	if err := db.remove(ctx, 3001, id); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(call(a, "GET", base, "", 200), `"tasks":[]`) {
		t.Fatal("tasks survived conversation deletion")
	}
}
