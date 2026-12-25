package webchat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/observe"
	"personal-agent/internal/webprompt"
)

const configAB = `{"id":42,"audience":"all","rollout_percent":100,"b_percent":50,"a":{"prompt":"default","model":"primary"},"b":{"prompt":"concise","model":"fast"}}`

func testExperiment(t *testing.T, raw string) *experiment {
	t.Helper()
	path := filepath.Join(t.TempDir(), "experiment.json")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	e, err := loadExperiment(path, "synthetic", "light")
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestExperimentSelection(t *testing.T) {
	e := testExperiment(t, configAB)
	again := testExperiment(t, configAB)
	small := testExperiment(t, strings.Replace(configAB, "100", "20", 1))
	var countB, selected, smallB int
	for owner := int64(1); owner <= 10000; owner++ {
		x := e.assign(owner)
		if *x != *again.assign(owner) {
			t.Fatal("unstable on restart")
		}
		if x.Arm == "B" {
			countB++
		}
		if sub := small.assign(owner); sub != nil {
			selected++
			if sub.Arm != x.Arm {
				t.Fatal("cohort changed during rollout")
			}
			if sub.Arm == "B" {
				smallB++
			}
		}
	}
	if countB < 4700 || countB > 5300 || selected < 1800 || selected > 2200 || smallB < 850 || smallB > 1150 {
		t.Fatal(countB, selected, smallB)
	}
	targeted := testExperiment(t, strings.Replace(configAB, `"all"`, `"selected","users":[1001,1002]`, 1))
	if targeted.assign(1003) != nil || targeted.assign(0) != nil || targeted.assign(1001) == nil {
		t.Fatal("target audience ignored")
	}
	if x, err := loadExperiment("", "", ""); err != nil || x.assign(1001) != nil {
		t.Fatal("must default off")
	}
	changed := testExperiment(t, strings.Replace(configAB, "concise", "guided", 1))
	if changed.version == e.version {
		t.Fatal("mixing template revisions")
	}
	for _, invalid := range []string{
		"", configAB + configAB, strings.Replace(configAB, "50", "0", 1), strings.Replace(configAB, "100", "101", 1),
		strings.Replace(configAB, "all", "selected", 1), strings.Replace(configAB, `"all"`, `"all","users":[1]`, 1),
		strings.Replace(configAB, `"all"`, `"selected","users":[1,1]`, 1), strings.Replace(configAB, "fast", "unconfigured", 1),
		strings.Replace(configAB, "concise", "any private prompt", 1), strings.Replace(configAB, "rollout_percent", "typo", 1),
	} {
		file := filepath.Join(t.TempDir(), "bad")
		if err := os.WriteFile(file, []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadExperiment(file, "synthetic", "light"); err != errExperiment {
			t.Fatal("accepted invalid config", invalid)
		}
	}
}

func TestExperimentRoutingAndIsolation(t *testing.T) {
	type input struct {
		Model    string
		Messages []message
	}
	calls := make(chan input, 8)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in input
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		calls <- in
		if in.Model == "light" {
			w.WriteHeader(404)
			return
		}
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"private-answer"},"done":true,"prompt_eval_count":14,"eval_count":7}`)
	}))
	defer model.Close()
	db := savedTurn{saved: make(chan turn, 4)}
	s := testServer(t, db, model.URL)
	s.operatorID = 999999
	s.fast = "light"
	s.experiment = testExperiment(t, configAB)
	api := s.routes()
	var a, b int64
	for id := int64(1); a == 0 || b == 0; id++ {
		if s.experiment.assign(id).Arm == "A" {
			a = id
		} else {
			b = id
		}
	}
	for _, id := range []int64{a, b, b} {
		token := signIn(s, id)
		if request(api, "POST", "/v1/chat", `{"message":"x","variant":"B"}`, token).Code != 400 {
			t.Fatal("client override")
		}
		q := `{"message":"hi"}`
		if id == b {
			q = `{"message":"分析 private-message"}`
		}
		w := httptest.NewRecorder()
		api.ServeHTTP(w, streamRequest(testOrigin, token, q))
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"can_rate":true`) || strings.Contains(w.Body.String(), "experiment") {
			t.Fatal("bad stream", w.Body)
		}
		v := <-db.saved
		if v.Feedback == nil || v.Feedback.ID != w.Header().Get("X-Trace-Id") {
			t.Fatal("missing feedback link")
		}
		tr, err := recent(s.journal.dir, v.Feedback.ID)
		if err != nil || len(tr) != 1 || tr[0].Experiment == nil || *tr[0].Experiment != *s.experiment.assign(id) {
			t.Fatal(tr, err)
		}
		if id == b {
			first := <-calls
			if first.Model != "light" || first.Messages[0].Content != webprompt.Text("concise") || len(tr[0].Calls) != 2 || !tr[0].Calls[1].Fallback {
				t.Fatal(first, tr)
			}
		}
		final := <-calls
		if final.Model != "synthetic" || final.Messages[0].Content != webprompt.Text(tr[0].Experiment.Prompt) || tr[0].Calls[0].Reason != "experiment" {
			t.Fatal(final, tr)
		}
	}
	if request(api, "GET", "/v1/experiments", "", "").Code != 401 || request(api, "GET", "/v1/experiments", "", signIn(s, a)).Code != 403 {
		t.Fatal("unprivileged report")
	}
	w := request(api, "GET", "/v1/experiments", "", signIn(s, s.operatorID))
	var rows []armReport
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &rows) != nil || len(rows) != 2 || rows[0].Arm != "A" || rows[0].Requests != 1 || rows[1].Fallbacks != 2 {
		t.Fatal(w.Body)
	}
	for _, forbidden := range []string{"synthetic", "light", "private-", "owner", "trace_id", "conversation_id", webprompt.Base} {
		if strings.Contains(w.Body.String(), forbidden) {
			t.Fatal("private report field", forbidden)
		}
	}
}

func TestExperimentReportWindow(t *testing.T) {
	s := testServer(t, nil, "")
	s.experiment = testExperiment(t, configAB)
	now := time.Now().UTC()
	x := &exposure{42, s.experiment.version, "B", s.experiment.B}
	cost := 0.002
	tr := trace{Start: now, Experiment: x, Status: 200, Calls: []observe.Call{
		{Failure: "not_ready", Input: 10, Estimated: true}, {Fallback: true, Offset: 40, TTFT: 100, Input: 12, Output: 5, Cost: &cost, OK: true}}}
	record := func() {
		t.Helper()
		if err := s.journal.record(&tr); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 120; i++ {
		tr.ID = randomID()
		tr.Duration = int64(i)
		record()
		if i == 1 {
			record()
			ref := feedbackRef{tr.ID, now.Format(time.DateOnly), 0}
			for _, rating := range []int{1, 1, 0, -1} {
				if err := s.journal.rate(ref, rating); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	tr.ID = randomID()
	tr.Status = 0
	record()
	tr.ID = randomID()
	tr.Status = 429
	tr.Calls = []observe.Call{{Failure: "budget", Input: 10000}}
	record()
	tr.Start = now.AddDate(0, 0, -7)
	tr.ID = randomID()
	record()
	tr.Start = now.AddDate(0, 0, -6)
	tr.ID = randomID()
	record()
	rows, err := s.experimentReport(context.Background(), now)
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	a, b := rows[0], rows[1]
	if a.Requests != 0 || a.Cost != nil || b.Requests != 122 || b.Success != 120 || b.Blocked != 2 || b.P50 != 60 || b.P95 != 114 || b.FirstToken != 140 || b.StreamSamples != 120 || b.Helpful != 0 || b.Unhelpful != 1 || b.Fallbacks != 120 || b.Calls != 240 || b.Estimated != 120 || b.Priced != 120 || b.Cost == nil || *b.Cost < 0.23999 || *b.Cost > 0.24001 || b.Input != 2640 || b.Output != 600 {
		t.Fatalf("report %+v %+v", a, b)
	}
}

func testPostgresFeedback(t *testing.T, s *server) {
	t.Helper()
	s.experiment = testExperiment(t, strings.Replace(configAB, "fast", "primary", 1))
	defer func() { s.experiment = nil }()
	api := s.routes()
	a, b := signIn(s, 3011), signIn(s, 3012)
	w := request(api, "POST", "/v1/chat", `{"message":"synthetic"}`, a)
	var result chatResult
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || !result.CanRate {
		t.Fatal(w.Code, w.Body)
	}
	feedback := func(token string, body string, bound bool, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", testOrigin+"/v1/feedback", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", testOrigin)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		if bound {
			r.Header.Set("X-Webchat-Session", sessionTag(r))
		}
		out := httptest.NewRecorder()
		api.ServeHTTP(out, r)
		if out.Code != want {
			t.Fatalf("expected %d got %d", want, out.Code)
		}
	}
	vote := fmt.Sprintf(`{"conversation_id":%q,"revision":1,"rating":1}`, result.ID)
	feedback(a, vote, false, 401)
	feedback(b, vote, true, 404)
	feedback(a, strings.Replace(vote, `"revision":1`, `"revision":2`, 1), true, 404)
	feedback(a, strings.Replace(vote, `"rating":1`, `"rating":9`, 1), true, 400)
	feedback(a, strings.Replace(vote, `"rating":1`, `"rating":1,"arm":"B"`, 1), true, 400)
	feedback(a, vote, true, 204)
	feedback(a, vote, true, 204)
	path := "/v1/conversations/" + result.ID
	for _, rating := range []int{-1, 0, 1} {
		feedback(a, strings.Replace(vote, `"rating":1`, fmt.Sprintf(`"rating":%d`, rating), 1), true, 204)
		history := request(api, "GET", path, "", a)
		var turns []turn
		if history.Code != 200 || json.Unmarshal(history.Body.Bytes(), &turns) != nil || len(turns) != 1 || turns[0].Feedback == nil || turns[0].Feedback.Rating != rating {
			t.Fatal(history.Body)
		}
	}
	if request(api, "DELETE", path, "", a).Code != 204 {
		t.Fatal("delete")
	}
	feedback(a, vote, true, 404)
}

// Both arms receive the same synthetic question; no users, stored messages,
// private knowledge or external services are involved.
func TestExperimentLocalQwen(t *testing.T) {
	if os.Getenv("WEBCHAT_TEST_QWEN") != "1" {
		t.Skip("requires both local Qwen models")
	}
	const primary, fast = "qwen3.6:35b", "qwen3.5:4b"
	db := savedTurn{saved: make(chan turn, 2)}
	s := testServer(t, db, "http://127.0.0.1:11434")
	s.model.model, s.fast, s.model.client = primary, fast, client(90*time.Second)
	path := filepath.Join(t.TempDir(), "sample.json")
	if err := os.WriteFile(path, []byte(configAB), 0600); err != nil {
		t.Fatal(err)
	}
	e, err := loadExperiment(path, primary, fast)
	if err != nil {
		t.Fatal(err)
	}
	s.experiment = e
	api := s.routes()
	for _, arm := range []string{"A", "B"} {
		owner := int64(1)
		for e.assign(owner).Arm != arm {
			owner++
		}
		w := httptest.NewRecorder()
		api.ServeHTTP(w, streamRequest(testOrigin, signIn(s, owner), `{"message":"只回复数字，10 加 7 等于多少？"}`))
		if !strings.Contains(w.Body.String(), "event: done") || len(db.saved) != 1 || !strings.Contains((<-db.saved).Answer, "17") {
			t.Fatal("incorrect answer or incomplete stream", arm)
		}
		rows, err := recent(s.journal.dir, w.Header().Get("X-Trace-Id"))
		if err != nil || len(rows) != 1 || rows[0].Status != 200 || rows[0].Experiment == nil || rows[0].Experiment.Arm != arm || len(rows[0].Calls) != 1 {
			t.Fatal("incomplete trace", arm, err)
		}
		call := rows[0].Calls[0]
		if call.Tier != e.assign(owner).Model || call.TTFT == 0 || call.Estimated || !call.OK {
			t.Fatal("unexpected model or usage", call)
		}
		t.Logf("%s %s: first token %dms, total %dms, input %d, output %d", arm, call.Tier, (call.Offset+call.TTFT)/1000, rows[0].Duration/1000, call.Input, call.Output)
	}
}

func TestExperimentDisabledAndUnassigned(t *testing.T) {
	path := filepath.Join(t.TempDir(), "experiment.json")
	if err := os.WriteFile(path, []byte(configAB), 0600); err != nil {
		t.Fatal(err)
	}
	for _, fast := range []string{"", "synthetic"} {
		if _, err := loadExperiment(path, "synthetic", fast); err != errExperiment {
			t.Fatal("accepted unavailable fast model")
		}
	}
	s := testServer(t, &fakeStore{}, "")
	s.fast = "light"
	s.experiment = testExperiment(t, strings.Replace(configAB, `"all"`, `"selected","users":[1001]`, 1))
	s.model.client = &http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
		var in struct {
			Model    string
			Messages []message
		}
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil || in.Model != "light" || in.Messages[0].Content != webprompt.Base {
			t.Fatal("default routing changed", in)
		}
		w := httptest.NewRecorder()
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"ok"},"done":true}`)
		return w.Result(), nil
	})}
	api := s.routes()
	for i := 0; i < 2; i++ {
		w := request(api, "POST", "/v1/chat", `{"message":"hi"}`, signIn(s, 2002))
		rows, err := recent(s.journal.dir, w.Header().Get("X-Trace-Id"))
		if w.Code != 200 || strings.Contains(w.Body.String(), "can_rate") || err != nil || len(rows) != 1 || rows[0].Experiment != nil {
			t.Fatal("unenrolled user exposed", w.Body, err)
		}
		s.experiment = nil
	}
}

func TestExperimentRatingRetention(t *testing.T) {
	s := testServer(t, nil, "")
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -retentionDays)
	ref := feedbackRef{ID: randomID(), Day: old.Format(time.DateOnly)}
	if err := s.journal.rate(ref, 1); err != errMissing {
		t.Fatal("expired vote accepted", err)
	}
	rows := []turn{{Feedback: &ref}}
	s.journal.hydrateRatings(rows)
	if rows[0].Feedback != nil {
		t.Fatal("expired feedback control")
	}
	oldFile := filepath.Join(s.journal.dir, old.Format(ratingFile))
	if err := os.WriteFile(oldFile, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	ref.Day = now.Format(time.DateOnly)
	if err := s.journal.rate(ref, 1); err != nil {
		t.Fatal(err)
	}
	reopened, err := openJournal(s.journal.dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatal("old ratings retained")
	}
	raw, err := os.ReadFile(filepath.Join(reopened.dir, now.Format(ratingFile)))
	if err != nil || strings.TrimSpace(string(raw)) != fmt.Sprintf(`{"%s":1}`, ref.ID) {
		t.Fatal("unexpected rating metadata", err)
	}
}
