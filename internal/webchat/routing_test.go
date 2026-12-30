package webchat

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/observe"
)

func TestRouteAndDailyBudget(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var q struct{ Model string }
		if json.NewDecoder(r.Body).Decode(&q) != nil {
			t.Error("bad input")
		}
		if q.Model == "fast-private" {
			http.Error(w, "private", 404)
			return
		}
		if q.Model != "synthetic" {
			t.Error("unexpected model")
		}
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"private"},"prompt_eval_count":60,"eval_count":40,"done":true}`)
	}))
	defer upstream.Close()
	s := testServer(t, &fakeStore{}, upstream.URL)
	s.fast = "fast-private"
	s.dailyLimit = 2260
	api := s.routes()
	a, b := signIn(s, 1001), signIn(s, 1002)
	ask := func(token, msg string, code int) trace {
		t.Helper()
		w := request(api, "POST", "/v1/chat", `{"message":"`+msg+`"}`, token)
		rows, e := recent(s.journal.dir, w.Header().Get("X-Trace-ID"))
		if w.Code != code || e != nil || len(rows) != 1 || rows[0].Status != code {
			t.Fatalf("%d %+v %v", w.Code, rows, e)
		}
		raw, _ := json.Marshal(rows)
		if strings.Contains(string(raw), "private") {
			t.Fatal("private value in trace")
		}
		return rows[0]
	}
	row := ask(a, "private", 200)
	if len(row.Calls) != 2 || row.Calls[0].Tier != "fast" || row.Calls[0].Failure != "not_ready" || !row.Calls[1].Fallback || row.Calls[1].Estimated || row.Calls[1].Output != 40 {
		t.Fatal(row)
	}
	row = ask(a, "private", 429)
	if len(row.Calls) != 1 || row.Calls[0].Failure != "budget" || calls.Load() != 2 {
		t.Fatal(row)
	}
	row = ask(b, "分析 private", 200)
	if len(row.Calls) != 1 || row.Calls[0].Reason != "complex" || row.Calls[0].Tier != "primary" || calls.Load() != 3 {
		t.Fatal(row)
	}
}

func TestStreamNeverRetriesAfterOutput(t *testing.T) {
	var attempts atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"abc"},"done":false}`)
	}))
	defer upstream.Close()
	s := testServer(t, nil, upstream.URL)
	s.fast = "fast"
	tr := &trace{ID: randomID(), Start: time.Now()}
	got := ""
	_, err := s.infer(t.Context(), tr, 1001, nil, nil, "hi", "", func(p string) error { got += p; return nil }, nil, false)
	if !errors.Is(err, errModel) || got != "abc" || attempts.Load() != 1 || len(tr.Calls) != 1 || tr.Calls[0].TTFT == 0 || tr.Calls[0].Output != 1 {
		t.Fatal(err, tr)
	}
	t.Setenv("PA_MAX_MODEL_CALLS", "1")
	tr = &trace{ID: randomID(), Start: time.Now()}
	_, err = s.infer(t.Context(), tr, 1001, nil, nil, "hi", "", nil, nil, false)
	if !errors.Is(err, observe.ErrBudget) || attempts.Load() != 2 || len(tr.Calls) != 2 || tr.Calls[1].Failure != "budget" {
		t.Fatal(err, tr)
	}
}

func TestRouteHonorsUpstreamAdmissionAndContext(t *testing.T) {
	var attempts atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer upstream.Close()
	s := testServer(t, nil, upstream.URL)
	s.fast = "fast"
	for _, history := range [][]chat.Turn{nil, {{Question: "x", Answer: "y"}}} {
		tr := &trace{ID: randomID(), Start: time.Now()}
		_, err := s.infer(t.Context(), tr, 1, history, nil, "hi", "", nil, nil, false)
		if !errors.Is(err, errBusy) || len(tr.Calls) != 1 || tr.Calls[0].Failure != "busy" || (tr.Calls[0].Tier == "fast") != (len(history) == 0) {
			t.Fatal(err, tr)
		}
	}
	if attempts.Load() != 2 {
		t.Fatal("retried admission failure")
	}
}
