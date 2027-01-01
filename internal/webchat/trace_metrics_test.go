package webchat

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/modeltrace"
	"personal-agent/internal/observe"
	"personal-agent/internal/policy"
)

func writeJSONL(t *testing.T, dir string, day time.Time, lines ...string) string {
	t.Helper()
	path := filepath.Join(dir, day.UTC().Format(traceFile))
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type failingHistoryStore struct {
	fakeStore
	historyErr error
}

func (f *failingHistoryStore) history(_ context.Context, _ int64, _ string, _ int64) ([]turn, error) {
	if f.historyErr != nil {
		return nil, f.historyErr
	}
	return nil, errMissing
}

func TestScheduledPromptTraceStatusMapping(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name       string
		statusCode int
		cancelCtx  bool
		timeoutCtx bool
		storeErr   error
		wantStatus int
		wantKind   string
	}{
		{name: "upstream_502", statusCode: 500, wantStatus: 502, wantKind: errorKindUpstream},
		{name: "busy_429", statusCode: 429, wantStatus: 429, wantKind: errorKindBusy},
		{name: "timeout_504", timeoutCtx: true, wantStatus: 504, wantKind: errorKindTimeout},
		{name: "cancelled_504", cancelCtx: true, wantStatus: 504, wantKind: errorKindCancelled},
		{name: "internal_503", storeErr: errors.New("db down"), wantStatus: 503, wantKind: errorKindInternal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stop := make(chan struct{})
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.timeoutCtx || tc.cancelCtx {
					select {
					case <-r.Context().Done():
					case <-stop:
					}
					return
				}
				if tc.statusCode > 0 {
					w.WriteHeader(tc.statusCode)
				}
			}))
			defer func() {
				close(stop)
				model.Close()
			}()
			db := &failingHistoryStore{historyErr: tc.storeErr}
			s := testServer(t, db, model.URL)
			ctx := context.Background()
			var cancel context.CancelFunc
			if tc.timeoutCtx {
				ctx, cancel = context.WithTimeout(ctx, 25*time.Millisecond)
				defer cancel()
			} else if tc.cancelCtx {
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			task := schedRow{ID: randomID(), Conv: randomID(), NextRunAt: now}
			err := s.runScheduledPrompt(ctx, nil, 1001, task, "daily check", now.Add(time.Hour), "")
			if err == nil {
				t.Fatal("expected error")
			}
			rows, rerr := recent(s.journal.dir, "")
			if rerr != nil || len(rows) != 1 {
				t.Fatalf("rows=%d err=%v", len(rows), rerr)
			}
			tr := rows[0]
			if tr.Status != tc.wantStatus {
				t.Fatalf("status=%d want %d", tr.Status, tc.wantStatus)
			}
			if tr.Owner != 1001 || tr.Entry != traceEntryScheduledPrompt || tr.Stream != traceStreamJSON {
				t.Fatalf("unexpected trace meta: %+v", tr)
			}
			if tr.ErrorKind != tc.wantKind {
				t.Fatalf("error_kind=%q want %q", tr.ErrorKind, tc.wantKind)
			}
		})
	}
}

func TestTaskTraceRecordsOwnerAndEntry(t *testing.T) {
	s := testServer(t, &fakeStore{}, "")
	h := s.routes()
	token := signIn(s, 2002)
	// Invalid grant payload still authenticates owner=2002 and writes a trace.
	res := taskHTTP(h, token, "", "POST", "/v1/grants", `{"tool":"invalid","enabled":true}`)
	if res.Code != 400 {
		t.Fatalf("status=%d want 400", res.Code)
	}
	tid := res.Header().Get("X-Trace-Id")
	rows, err := recent(s.journal.dir, tid)
	if err != nil || len(rows) != 1 {
		t.Fatalf("missing trace: %v %v", rows, err)
	}
	tr := rows[0]
	if tr.Owner != 2002 || tr.Entry != traceEntryTaskAction || tr.Stream != traceStreamJSON || tr.ErrorKind != errorKindInvalid {
		t.Fatalf("unexpected task trace: %+v", tr)
	}
}

func TestStreamWhitespaceDoesNotPolluteTTFTAndRecordsFirstAnswer(t *testing.T) {
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher := w.(http.Flusher)
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"   \n\t "},"done":false}`)
		flusher.Flush()
		time.Sleep(45 * time.Millisecond)
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"Hello"},"done":false}`)
		flusher.Flush()
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":" world"},"done":true,"prompt_eval_count":15,"eval_count":6}`)
	}))
	defer model.Close()
	db := savedTurn{saved: make(chan turn, 1)}
	s := testServer(t, db, model.URL)
	token := signIn(s, 1001)
	finished := make(chan struct{})
	h := s.routes()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		h.ServeHTTP(w, r)
	}))
	defer api.Close()

	resp, err := client(4 * time.Second).Do(streamRequest(api.URL, token, `{"message":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	<-finished

	tid := resp.Header.Get("X-Trace-Id")
	rows, err := recent(s.journal.dir, tid)
	if err != nil || len(rows) != 1 {
		t.Fatalf("missing trace %v", err)
	}
	tr := rows[0]
	if tr.Entry != traceEntryChat || tr.Stream != traceStreamSSE || tr.StreamError != "" {
		t.Fatalf("unexpected meta: %+v", tr)
	}
	if tr.FirstAnswer < 40_000 {
		t.Fatalf("first_answer_us=%d expected >= 40000 after whitespace delay", tr.FirstAnswer)
	}
	if len(tr.Calls) != 1 || tr.Calls[0].TTFT < 40_000 {
		t.Fatalf("model ttft_us=%+v expected >= 40000", tr.Calls)
	}
	if tr.FirstAnswer < tr.Calls[0].TTFT {
		t.Fatalf("first_answer_us (%d) should be >= model ttft_us (%d)", tr.FirstAnswer, tr.Calls[0].TTFT)
	}
}

type failOnDoneWriter struct {
	*httptest.ResponseRecorder
}

func (w *failOnDoneWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "event: done") {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseRecorder.Write(p)
}

func (w *failOnDoneWriter) WriteString(s string) (int, error) {
	if strings.Contains(s, "event: done") {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseRecorder.WriteString(s)
}

func (w *failOnDoneWriter) Flush() {}

func TestStreamErrorRecordedOnDoneWriteFailure(t *testing.T) {
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"ok"},"done":true,"prompt_eval_count":5,"eval_count":2}`)
	}))
	defer model.Close()
	s := testServer(t, &fakeStore{}, model.URL)
	rec := httptest.NewRecorder()
	fw := &failOnDoneWriter{ResponseRecorder: rec}
	s.routes().ServeHTTP(fw, streamRequest(testOrigin, signIn(s, 1001), `{"message":"hi"}`))
	tid := rec.Header().Get("X-Trace-Id")
	rows, err := recent(s.journal.dir, tid)
	if err != nil || len(rows) != 1 {
		t.Fatalf("missing trace %v", err)
	}
	tr := rows[0]
	if tr.Status != 200 || tr.StreamError != streamErrorWriteFailed || tr.ErrorKind != errorKindStreamFailed {
		t.Fatalf("expected stream_error=write_failed & error_kind=stream_failed, got %+v", tr)
	}
}

func TestJSONLRobustnessLargeLineAndMalformedSkipping(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "traces")
	if _, err := openJournal(dir); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	bigID := randomID()
	normalID := randomID()
	// Create a >96 KiB valid trace line (exceeds default 64 KiB bufio.Scanner buffer).
	bigSpans := make([]span, 0, 2200)
	for i := 0; i < 2200; i++ {
		bigSpans = append(bigSpans, span{Stage: "ollama.chat", Offset: int64(i * 10), Duration: 10, OK: true})
	}
	bigLine := mustJSON(t, trace{
		ID:       bigID,
		Start:    now.Add(-2 * time.Minute),
		Status:   200,
		Duration: 150_000,
		Owner:    1001,
		Entry:    traceEntryChat,
		Stream:   traceStreamJSON,
		Spans:    bigSpans,
	})
	if len(bigLine) < 90_000 {
		t.Fatalf("expected >90KB line, got %d", len(bigLine))
	}
	normalLine := mustJSON(t, trace{
		ID:       normalID,
		Start:    now.Add(-1 * time.Minute),
		Status:   200,
		Duration: 80_000,
		Owner:    1002,
	})
	// Include malformed JSON, invalid trace_id, and truncated trailing line.
	path := filepath.Join(dir, now.Format(traceFile))
	raw := strings.Join([]string{
		`{"broken":`,
		`{"trace_id":"not-a-hex-id","status":200}`,
		bigLine,
		normalLine,
		`{"trace_id":"` + randomID() + `","status":200`, // truncated tail without newline
	}, "\n")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}

	rows, malformed, err := loadTraces(dir, now.Add(-time.Hour), now.Add(time.Minute), false)
	if err != nil {
		t.Fatalf("loadTraces failed: %v", err)
	}
	if malformed != 3 {
		t.Fatalf("malformed=%d want 3", malformed)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d traces, want 2", len(rows))
	}

	// Verify reader handles an explicit >maxTraceLineBytes line without aborting the file.
	r := bufio.NewReader(strings.NewReader(strings.Repeat("x", 100) + "\nok\n"))
	_, tooLong, eof, rerr := readTraceLine(r, 50)
	if rerr != nil || !tooLong || eof {
		t.Fatalf("tooLong=%v eof=%v err=%v", tooLong, eof, rerr)
	}
	line, tooLong, _, rerr := readTraceLine(r, 50)
	if rerr != nil || tooLong || string(line) != "ok\n" {
		t.Fatalf("next line=%q tooLong=%v err=%v", line, tooLong, rerr)
	}
}

func TestTracesFilterBeforeTruncateCrossDayAndExactID(t *testing.T) {
	s := testServer(t, nil, "")
	s.operatorID = 9000
	h := s.routes()
	op := signIn(s, 9000)

	now := time.Now().UTC()
	yesterday := now.Add(-36 * time.Hour)
	rare1 := randomID()
	rare2 := randomID()
	delayedID := randomID()

	// Yesterday has 2 rare-owner traces and 1 admission record whose terminal line comes later.
	writeJSONL(t, s.journal.dir, yesterday,
		mustJSON(t, trace{ID: rare1, Start: yesterday, Owner: 7777, Status: 200, Duration: 250_000, Entry: traceEntryChat}),
		mustJSON(t, trace{ID: rare2, Start: yesterday.Add(time.Minute), Owner: 7777, Status: 502, Duration: 400_000, Entry: traceEntryScheduledPrompt}),
		mustJSON(t, trace{ID: delayedID, Start: yesterday.Add(2 * time.Minute), Owner: 8888, Status: 0}),
		mustJSON(t, trace{ID: delayedID, Start: yesterday.Add(2 * time.Minute), Owner: 8888, Status: 200, Duration: 900_000, Entry: traceEntryChat}),
	)

	// Today has 130 traces from owner 1001, pushing yesterday's traces past the 100-row cap.
	todayLines := make([]string, 0, 130)
	for i := 0; i < 130; i++ {
		todayLines = append(todayLines, mustJSON(t, trace{
			ID:       randomID(),
			Start:    now.Add(-time.Duration(i+1) * time.Second),
			Owner:    1001,
			Status:   200,
			Duration: int64(50_000 + i*1000),
			Entry:    traceEntryChat,
			Stream:   traceStreamSSE,
		}))
	}
	writeJSONL(t, s.journal.dir, now, todayLines...)

	// Low-frequency owner 7777 must NOT be missed despite >100 newer traces from owner 1001.
	w := request(h, "GET", "/v1/traces?owner=7777&window=7d", "", op)
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body)
	}
	var got []trace
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got) != 2 {
		t.Fatalf("expected 2 traces for rare owner, got %d (%v)", len(got), err)
	}

	// Exact ID query must ignore owner and narrow window filters.
	w = request(h, "GET", "/v1/traces?id="+delayedID+"&owner=1001&window=1h", "", op)
	if w.Code != 200 {
		t.Fatalf("exact id status=%d", w.Code)
	}
	got = nil
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got) != 1 || got[0].ID != delayedID || got[0].Status != 200 {
		t.Fatalf("exact id failed: %+v", got)
	}

	// Limit parameter 1..500 works and defaults to 100.
	w = request(h, "GET", "/v1/traces?window=7d&limit=150", "", op)
	if w.Code != 200 {
		t.Fatalf("limit status=%d", w.Code)
	}
	got = nil
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got) != 133 {
		t.Fatalf("expected all 133 traces with limit=150, got %d", len(got))
	}
}

func TestTraceMetricsFullWindowAggregationAuthAndLegacy(t *testing.T) {
	s := testServer(t, nil, "")
	s.operatorID = 9000
	h := s.routes()
	op := signIn(s, 9000)
	regular := signIn(s, 1001)

	// Auth checks: 401 unauthenticated, 403 non-operator.
	if code := request(h, "GET", "/v1/traces/metrics", "", "").Code; code != 401 {
		t.Fatalf("unauthenticated got %d want 401", code)
	}
	if code := request(h, "GET", "/v1/traces/metrics", "", regular).Code; code != 403 {
		t.Fatalf("non-operator got %d want 403", code)
	}

	// Invalid query parameters return 400.
	now := time.Now().UTC().Truncate(time.Second)
	badQueries := []string{
		"/v1/traces/metrics?window=30m",
		"/v1/traces/metrics?owner=0",
		"/v1/traces/metrics?owner=abc",
		"/v1/traces/metrics?entry=cli",
		"/v1/traces/metrics?stream=ws",
		"/v1/traces/metrics?outcome=bogus",
		"/v1/traces/metrics?error_kind=arbitrary",
		"/v1/traces/metrics?stage=drop_table",
		"/v1/traces/metrics?tier=gpt99",
		"/v1/traces/metrics?min_duration_ms=-1",
		"/v1/traces/metrics?sort=random",
		"/v1/traces/metrics?limit=0",
		"/v1/traces/metrics?limit=501",
		"/v1/traces/metrics?from=not-a-time",
		"/v1/traces/metrics?from=" + now.Format(time.RFC3339) + "&to=" + now.Add(-time.Hour).Format(time.RFC3339),
		"/v1/traces/metrics?from=" + now.Add(-8*24*time.Hour).Format(time.RFC3339) + "&to=" + now.Format(time.RFC3339),
	}
	for _, q := range badQueries {
		if code := request(h, "GET", q, "", op).Code; code != 400 {
			t.Fatalf("%s returned %d want 400", q, code)
		}
	}

	// Build 120 traces within the last 24h to prove metrics aggregate full window (>100),
	// handle legacy traces without new fields, exclude 0 TTFT/first_answer from percentiles,
	// and aggregate relay_hops, tiers, stages, errors, tokens, and throughput.
	costFast := 0.001
	costPrimary := 0.004
	var lines []string
	// 1) 110 completed SSE chat traces with durations 100ms..1190ms (step 10ms)
	for i := 0; i < 110; i++ {
		dur := int64(100_000 + i*10_000)
		fa := int64(40_000 + i*1_000)
		ttft := int64(30_000 + i*1_000)
		lines = append(lines, mustJSON(t, trace{
			ID:          randomID(),
			Start:       now.Add(-time.Duration(i+1) * 5 * time.Minute),
			Owner:       1001,
			Status:      200,
			Duration:    dur,
			Entry:       traceEntryChat,
			Stream:      traceStreamSSE,
			FirstAnswer: fa,
			Spans: []span{
				{Stage: "history", Offset: 0, Duration: 5_000, OK: true},
				{Stage: "ollama.chat", Offset: 5_000, Duration: dur - 5_000, OK: true},
			},
			Calls: []observe.Call{{
				Tier:      "primary",
				Reason:    "context",
				Duration:  200_000, // 0.2s -> 20 tokens / 0.2s = 100 tok/s
				TTFT:      ttft,
				Input:     50,
				Output:    20,
				Estimated: false,
				Cost:      &costPrimary,
				OK:        true,
				Path: &modeltrace.Path{
					Link:   &modeltrace.Result{Code: "ok", Duration: 210_000, Status: 200},
					Relay:  &modeltrace.Result{Code: "ok", Duration: 2_000, Status: 200},
					Ollama: &modeltrace.Result{Code: "ok", Duration: 200_000, Status: 200},
				},
			}},
		}))
	}
	// 2) Fallback trace (fast fails relay model_denied -> primary succeeds)
	lines = append(lines, mustJSON(t, trace{
		ID:       randomID(),
		Start:    now.Add(-10 * time.Minute),
		Owner:    1001,
		Status:   200,
		Duration: 2_500_000,
		Entry:    traceEntryChat,
		Stream:   traceStreamJSON,
		Spans:    []span{{Stage: "ollama.chat", Offset: 0, Duration: 2_400_000, OK: true}},
		Calls: []observe.Call{
			{
				Tier: "fast", Reason: "short", Duration: 20_000, Input: 10, Output: 0, Estimated: true, OK: false, Failure: "not_ready",
				Path: &modeltrace.Path{
					Link:  &modeltrace.Result{Code: "ok", Duration: 22_000, Status: 400},
					Relay: &modeltrace.Result{Code: "model_denied", Duration: 1_500, Status: 400},
				},
			},
			{
				Tier: "primary", Reason: "short", Duration: 2_000_000, Input: 10, Output: 40, Estimated: true, Fallback: true, Cost: &costFast, OK: true,
			},
		},
	}))
	// 3) Budget blocked trace (429)
	lines = append(lines, mustJSON(t, trace{
		ID:        randomID(),
		Start:     now.Add(-9 * time.Minute),
		Owner:     1002,
		Status:    429,
		Duration:  12_000,
		Entry:     traceEntryChat,
		Stream:    traceStreamJSON,
		ErrorKind: errorKindBudget,
		Calls:     []observe.Call{{Tier: "primary", Reason: "complex", Duration: 5_000, OK: false, Failure: "budget"}},
	}))
	// 4) Policy denied trace (403, legacy format without entry/stream/error_kind)
	lines = append(lines, mustJSON(t, trace{
		ID:        randomID(),
		Start:     now.Add(-8 * time.Minute),
		Owner:     1002,
		Status:    403,
		Duration:  8_000,
		Decisions: []observe.Decision{{Decision: policy.Decision{Tool: exportTool, Effect: policy.Deny, Reason: "disabled", Duration: 500}, Offset: 100}},
	}))
	// 5) Stream error trace with HTTP 200 (must count as error + stream_errors!)
	lines = append(lines, mustJSON(t, trace{
		ID:          randomID(),
		Start:       now.Add(-7 * time.Minute),
		Owner:       1001,
		Status:      200,
		Duration:    3_000_000,
		Entry:       traceEntryChat,
		Stream:      traceStreamSSE,
		StreamError: streamErrorClientDisconnected,
		ErrorKind:   errorKindStreamFailed,
	}))
	// 6) Upstream Ollama failure trace (legacy without error_kind -> dynamically derived as upstream)
	lines = append(lines, mustJSON(t, trace{
		ID:       randomID(),
		Start:    now.Add(-6 * time.Minute),
		Owner:    1001,
		Status:   502,
		Duration: 6_000_000,
		Spans:    []span{{Stage: "ollama.chat", Offset: 0, Duration: 5_900_000, OK: false}},
		Calls: []observe.Call{{
			Tier: "primary", Reason: "context", Duration: 5_900_000, Input: 20, Output: 0, Estimated: true, OK: false, Failure: "upstream",
			Path: &modeltrace.Path{
				Link:   &modeltrace.Result{Code: "ok", Duration: 5_910_000, Status: 502},
				Relay:  &modeltrace.Result{Code: "ok", Duration: 1_000, Status: 200},
				Ollama: &modeltrace.Result{Code: "http_error", Duration: 5_900_000, Status: 500},
			},
		}},
	}))
	// 7) Incomplete admission-only trace (status == 0)
	lines = append(lines, mustJSON(t, trace{
		ID:    randomID(),
		Start: now.Add(-5 * time.Minute),
		Owner: 1001,
	}))
	// 8) Malformed line
	lines = append(lines, `{malformed-jsonl-line`)

	// Group lines by UTC day so cross-midnight tests land in the right files.
	byDay := map[string][]string{}
	for _, line := range lines {
		var tmp struct {
			Start time.Time `json:"start"`
		}
		day := now.Format(traceFile)
		if json.Unmarshal([]byte(line), &tmp) == nil && !tmp.Start.IsZero() {
			day = tmp.Start.UTC().Format(traceFile)
		}
		byDay[day] = append(byDay[day], line)
	}
	for name, dayLines := range byDay {
		if err := os.WriteFile(filepath.Join(s.journal.dir, name), []byte(strings.Join(dayLines, "\n")+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	w := request(h, "GET", "/v1/traces/metrics?window=24h", "", op)
	if w.Code != 200 {
		t.Fatalf("metrics status=%d body=%s", w.Code, w.Body)
	}
	var m traceMetricsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}

	// Verify full-window counts (116 traces > 100 limit!).
	if m.Meta.SampleCount != 116 || m.Meta.IncompleteCount != 1 || m.Meta.MalformedLines != 1 {
		t.Fatalf("meta=%+v", m.Meta)
	}
	if m.Meta.BucketSeconds != 3600 || len(m.Buckets) != 24 {
		t.Fatalf("buckets=%d sec=%d", len(m.Buckets), m.Meta.BucketSeconds)
	}
	if m.Overview.Total != 116 || m.Overview.Completed != 115 || m.Overview.OK != 111 || m.Overview.Errors != 4 || m.Overview.Incomplete != 1 || m.Overview.StreamErrors != 1 {
		t.Fatalf("overview counts wrong: %+v", m.Overview)
	}
	// first_answer_us only counts the 110 traces where first_answer_us > 0 (never polluted by 0s!).
	if m.Overview.FirstAnswerUS.Count != 110 || m.Overview.FirstAnswerUS.P50 == nil || *m.Overview.FirstAnswerUS.P50 != 94_000 {
		t.Fatalf("first_answer_us wrong: %+v", m.Overview.FirstAnswerUS)
	}
	if m.Overview.ModelTTFTUS.Count != 110 || m.Overview.ModelTTFTUS.P50 == nil || *m.Overview.ModelTTFTUS.P50 != 84_000 {
		t.Fatalf("model_ttft_us wrong: %+v", m.Overview.ModelTTFTUS)
	}
	if m.Overview.FallbackCount != 1 || m.Overview.BudgetBlockedCount != 1 || m.Overview.PolicyDeniedCount != 1 {
		t.Fatalf("stability counts wrong: %+v", m.Overview)
	}
	// Effective output throughput: only the 110 actual calls (20 tokens / 0.2s = 100.0 tok/s).
	if m.Overview.Tokens.ActualCalls != 110 || m.Overview.Tokens.EstimatedCalls != 3 {
		t.Fatalf("token call counts wrong: %+v", m.Overview.Tokens)
	}
	if m.Overview.Tokens.EffectiveOutputTokPerS == nil || *m.Overview.Tokens.EffectiveOutputTokPerS < 99.9 || *m.Overview.Tokens.EffectiveOutputTokPerS > 100.1 {
		t.Fatalf("effective_output_tok_per_s=%v want ~100", m.Overview.Tokens.EffectiveOutputTokPerS)
	}
	if m.Overview.Tokens.CostComplete {
		t.Fatal("expected cost_complete=false because unpriced calls exist")
	}

	// Verify relay_hops breakdown distinguishes relay model_denied vs ollama http_error.
	hopByName := map[string]relayHopBreakdown{}
	for _, hp := range m.Breakdowns.RelayHops {
		hopByName[hp.Hop] = hp
	}
	if hopByName["relay"].ErrorCount != 1 || len(hopByName["relay"].TopCodes) != 1 || hopByName["relay"].TopCodes[0].Code != "model_denied" {
		t.Fatalf("relay hop wrong: %+v", hopByName["relay"])
	}
	if hopByName["ollama"].ErrorCount != 1 || len(hopByName["ollama"].TopCodes) != 1 || hopByName["ollama"].TopCodes[0].Code != "http_error" {
		t.Fatalf("ollama hop wrong: %+v", hopByName["ollama"])
	}

	// Verify legacy entries map to "unknown" and error kinds include dynamically derived ones.
	entryByName := map[string]entryBreakdown{}
	for _, e := range m.Breakdowns.Entries {
		entryByName[e.Entry] = e
	}
	if entryByName[traceEntryUnknown].Total != 3 {
		t.Fatalf("expected 3 legacy unknown-entry traces, got %+v", entryByName)
	}
	errKinds := map[string]int{}
	for _, eb := range m.Breakdowns.Errors {
		errKinds[eb.Kind] = eb.Count
	}
	for _, want := range []string{errorKindBudget, errorKindPolicyDenied, errorKindStreamFailed, errorKindUpstream} {
		if errKinds[want] != 1 {
			t.Fatalf("missing error_kind %q in %+v", want, errKinds)
		}
	}

	// Slowest top 10 starts with the 6s upstream error trace.
	if len(m.Slowest) != 10 || m.Slowest[0].DurationUS != 6_000_000 {
		t.Fatalf("slowest wrong: len=%d first=%+v", len(m.Slowest), m.Slowest)
	}
	if len(m.RecentErrors) != 4 {
		t.Fatalf("recent_errors len=%d want 4", len(m.RecentErrors))
	}

	// Verify empty filtered window returns null percentiles (never 0).
	emptyW := request(h, "GET", "/v1/traces/metrics?window=1h&owner=99999", "", op)
	if emptyW.Code != 200 {
		t.Fatalf("empty status=%d", emptyW.Code)
	}
	var emptyM traceMetricsResponse
	if err := json.Unmarshal(emptyW.Body.Bytes(), &emptyM); err != nil {
		t.Fatal(err)
	}
	if emptyM.Overview.DurationUS.P50 != nil || emptyM.Overview.FirstAnswerUS.P95 != nil || emptyM.Overview.ModelTTFTUS.P95 != nil {
		t.Fatalf("expected null percentiles for empty window: %+v", emptyM.Overview)
	}
	if emptyM.Meta.BucketSeconds != 300 || len(emptyM.Buckets) != 12 {
		t.Fatalf("1h buckets=%d sec=%d", len(emptyM.Buckets), emptyM.Meta.BucketSeconds)
	}
}

func TestTracesQueryFiltersSortingAndCacheInvalidation(t *testing.T) {
	s := testServer(t, nil, "")
	s.operatorID = 9000
	h := s.routes()
	op := signIn(s, 9000)

	base := time.Now().UTC().Add(-20 * time.Minute).Truncate(time.Second)
	idA := randomID()
	idB := randomID()
	idC := randomID()

	// Record initial traces via journal.record.
	if err := s.journal.record(&trace{
		ID: idA, Start: base, Owner: 1001, Status: 200, Duration: 6_000_000,
		Entry: traceEntryChat, Stream: traceStreamSSE, FirstAnswer: 200_000,
		Spans: []span{{Stage: "tool.gmail_search", Duration: 50_000, OK: true}},
		Calls: []observe.Call{{Tier: "primary", Reason: "context", TTFT: 150_000, OK: true}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.journal.record(&trace{
		ID: idB, Start: base.Add(2 * time.Minute), Owner: 1001, Status: 200, Duration: 1_500_000,
		Entry: traceEntryChat, Stream: traceStreamSSE, FirstAnswer: 800_000,
		Spans: []span{{Stage: "ollama.chat", Duration: 1_400_000, OK: true}},
		Calls: []observe.Call{{Tier: "fast", Reason: "short", TTFT: 700_000, OK: true}},
	}); err != nil {
		t.Fatal(err)
	}

	// Prime cache, then verify reads do not deadlock even while journal.mu is held.
	s.journal.mu.Lock()
	w := request(h, "GET", "/v1/traces?window=1h&sort=ttft_desc", "", op)
	s.journal.mu.Unlock()
	if w.Code != 200 {
		t.Fatalf("status=%d", w.Code)
	}
	var rows []trace
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil || len(rows) != 2 || rows[0].ID != idB || rows[1].ID != idA {
		t.Fatalf("ttft_desc order wrong: %+v", rows)
	}

	// Append a third trace and confirm cache refreshes immediately.
	if err := s.journal.record(&trace{
		ID: idC, Start: base.Add(5 * time.Minute), Owner: 1002, Status: 504, Duration: 9_000_000,
		Entry: traceEntryScheduledPrompt, Stream: traceStreamJSON, ErrorKind: errorKindTimeout,
		Spans: []span{{Stage: "ollama.chat", Duration: 8_900_000, OK: false}},
	}); err != nil {
		t.Fatal(err)
	}

	// Slowest sort + stage/tier/outcome/from-to filters.
	w = request(h, "GET", "/v1/traces?window=1h&sort=slowest&outcome=slow&min_duration_ms=5500", "", op)
	rows = nil
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil || len(rows) != 2 || rows[0].ID != idC || rows[1].ID != idA {
		t.Fatalf("slowest filter wrong: %+v", rows)
	}

	w = request(h, "GET", "/v1/traces?window=1h&stage=tool.gmail_search&tier=primary", "", op)
	rows = nil
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil || len(rows) != 1 || rows[0].ID != idA {
		t.Fatalf("stage+tier filter wrong: %+v", rows)
	}

	// Half-open [from, to): includes idA (at base) and excludes idB (at base+2m).
	w = request(h, "GET", "/v1/traces?from="+base.Format(time.RFC3339)+"&to="+base.Add(2*time.Minute).Format(time.RFC3339), "", op)
	rows = nil
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil || len(rows) != 1 || rows[0].ID != idA {
		t.Fatalf("half-open range wrong: %+v", rows)
	}
}

type panickingStore struct {
	fakeStore
}

func (*panickingStore) history(context.Context, int64, string, int64) ([]turn, error) {
	panic("boom")
}

func TestReviewEdgeCasesTodayMinus7PanicBusyAndContextSummaryBudget(t *testing.T) {
	// 1) Exact ID lookup covers today-7 UTC file aligned with window=7d.
	s := testServer(t, nil, "")
	s.operatorID = 9000
	h := s.routes()
	op := signIn(s, 9000)
	now := time.Now().UTC()
	boundary := now.Add(-7*24*time.Hour + 15*time.Minute).Truncate(time.Second)
	boundaryID := randomID()
	writeJSONL(t, s.journal.dir, boundary, mustJSON(t, trace{
		ID: boundaryID, Start: boundary, Owner: 1001, Status: 200, Duration: 120_000, Entry: traceEntryChat,
	}))
	w7d := request(h, "GET", "/v1/traces?window=7d", "", op)
	if w7d.Code != 200 || !strings.Contains(w7d.Body.String(), boundaryID) {
		t.Fatalf("window=7d missed today-7 boundary trace: %d %s", w7d.Code, w7d.Body)
	}
	wid := request(h, "GET", "/v1/traces?id="+boundaryID, "", op)
	if wid.Code != 200 || !strings.Contains(wid.Body.String(), boundaryID) {
		t.Fatalf("exact id missed today-7 boundary trace: %d %s", wid.Code, wid.Body)
	}

	// 2) Empty metrics window keeps duration_us.avg as explicit JSON null.
	emptyW := request(h, "GET", "/v1/traces/metrics?window=1h&owner=99999", "", op)
	if emptyW.Code != 200 {
		t.Fatalf("empty metrics status=%d", emptyW.Code)
	}
	var raw map[string]any
	if err := json.Unmarshal(emptyW.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	durMap := raw["overview"].(map[string]any)["duration_us"].(map[string]any)
	avgVal, hasAvg := durMap["avg"]
	if !hasAvg || avgVal != nil {
		t.Fatalf("expected explicit duration_us.avg=null, got present=%v val=%v", hasAvg, avgVal)
	}

	// 3) Explicit errBusy takes precedence over an earlier context_summary budget call.
	trBusy := &trace{
		Status: 429,
		Calls: []observe.Call{
			{Tier: "primary", Reason: "context_summary", OK: false, Failure: "budget"},
			{Tier: "primary", Reason: "context", OK: false, Failure: "busy"},
		},
	}
	if got := classifyError(trBusy, errBusy); got != errorKindBusy {
		t.Fatalf("classifyError(errBusy) = %q, want %q", got, errorKindBusy)
	}

	// 4) runScheduledPrompt panic sets non-nil error and records 500/internal trace.
	ps := testServer(t, &panickingStore{}, "")
	err := ps.runScheduledPrompt(context.Background(), nil, 1001, schedRow{ID: randomID(), Conv: randomID(), NextRunAt: now}, "hi", now.Add(time.Hour), "")
	if err == nil {
		t.Fatal("expected non-nil error on scheduled prompt panic")
	}
	rows, rerr := recent(ps.journal.dir, "")
	if rerr != nil || len(rows) != 1 || rows[0].Status != 500 || rows[0].ErrorKind != errorKindInternal {
		t.Fatalf("unexpected panic trace: %+v err=%v", rows, rerr)
	}

	// 5) summarizeContextModel records context_summary without consuming s.infer's PA_MAX_MODEL_CALLS budget.
	t.Setenv("PA_MAX_MODEL_CALLS", "1")
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"ok summary or reply"},"done":true,"prompt_eval_count":10,"eval_count":5}`)
	}))
	defer model.Close()
	cs := testServer(t, &fakeStore{}, model.URL)
	tr := &trace{ID: randomID(), Start: time.Now()}
	summary, serr := cs.summarizeContextModel(context.Background(), tr, 1001, "", []turn{{Revision: 1, Question: "项目目标", Answer: "推进发布"}})
	if serr != nil || summary == "" {
		t.Fatalf("summarizeContextModel failed: %q %v", summary, serr)
	}
	ans, ierr := cs.infer(context.Background(), tr, 1001, nil, nil, "你好", randomID(), nil, nil, false)
	if ierr != nil || ans == "" {
		t.Fatalf("infer should not be blocked by context_summary call under PA_MAX_MODEL_CALLS=1: %q %v", ans, ierr)
	}
	if len(tr.Calls) != 2 || tr.Calls[0].Reason != "context_summary" || tr.Calls[1].Reason != "short" {
		t.Fatalf("unexpected recorded calls: %+v", tr.Calls)
	}
}

type panicOnDoneWriter struct {
	*httptest.ResponseRecorder
}

func (w *panicOnDoneWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "event: done") {
		panic("writer exploded")
	}
	return w.ResponseRecorder.Write(p)
}

func (w *panicOnDoneWriter) WriteString(s string) (int, error) {
	if strings.Contains(s, "event: done") {
		panic("writer exploded")
	}
	return w.ResponseRecorder.WriteString(s)
}

func (w *panicOnDoneWriter) Flush() {}

func TestExpertBlindReviewHardening(t *testing.T) {
	// 1) GET /v1/traces/metrics must reject any query containing id (even valid 32-hex or empty).
	s := testServer(t, nil, "")
	s.operatorID = 9000
	h := s.routes()
	op := signIn(s, 9000)
	validHex := randomID()
	for _, path := range []string{
		"/v1/traces/metrics?id=" + validHex + "&window=1h",
		"/v1/traces/metrics?id=" + validHex,
		"/v1/traces/metrics?id=",
		"/v1/traces/metrics?id=%ZZ",
		"/v1/traces?id=%ZZ",
		"/v1/traces/owners?window=%ZZ",
	} {
		if code := request(h, "GET", path, "", op).Code; code != 400 {
			t.Fatalf("%s returned %d, want 400", path, code)
		}
	}

	// 2) Per-day file cache invalidates on file replacement even with identical size and mtime (os.SameFile).
	dir := filepath.Join(t.TempDir(), "traces")
	if _, err := openJournal(dir); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	id1 := strings.Repeat("a", 32)
	id2 := strings.Repeat("b", 32)
	line1 := mustJSON(t, trace{ID: id1, Start: now, Owner: 1001, Status: 200, Duration: 100_000}) + "\n"
	line2 := mustJSON(t, trace{ID: id2, Start: now, Owner: 1001, Status: 200, Duration: 100_000}) + "\n"
	if len(line1) != len(line2) {
		t.Fatalf("expected identical line lengths: %d vs %d", len(line1), len(line2))
	}
	dayPath := filepath.Join(dir, now.Format(traceFile))
	if err := os.WriteFile(dayPath, []byte(line1), 0600); err != nil {
		t.Fatal(err)
	}
	fixedTime := now.Add(-time.Minute)
	if err := os.Chtimes(dayPath, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}
	rows, _, err := loadTraces(dir, now.Add(-time.Hour), now.Add(time.Hour), false)
	if err != nil || len(rows) != 1 || rows[0].ID != id1 {
		t.Fatalf("initial cache prime failed: %+v err=%v", rows, err)
	}
	// Atomically replace with a brand new file of identical size and identical mtime.
	tmpPath := dayPath + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(line2), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tmpPath, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmpPath, dayPath); err != nil {
		t.Fatal(err)
	}
	rows, _, err = loadTraces(dir, now.Add(-time.Hour), now.Add(time.Hour), false)
	if err != nil || len(rows) != 1 || rows[0].ID != id2 {
		t.Fatalf("cache did not detect replaced inode with same size & mtime: %+v err=%v", rows, err)
	}

	// 3) Over-4MiB corrupt line (4.5 MiB) spanning multiple bufio.Reader buffers is skipped and followed by valid trace.
	oversizedDir := filepath.Join(t.TempDir(), "oversized")
	if _, err := openJournal(oversizedDir); err != nil {
		t.Fatal(err)
	}
	validAfter := randomID()
	hugeBad := `{"junk":"` + strings.Repeat("x", (4<<20)+(512<<10)) + `"}`
	validLine := mustJSON(t, trace{ID: validAfter, Start: now, Owner: 1001, Status: 200, Duration: 55_000})
	oversizedPath := filepath.Join(oversizedDir, now.Format(traceFile))
	if err := os.WriteFile(oversizedPath, []byte(hugeBad+"\n"+validLine+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	rows, malformed, err := loadTraces(oversizedDir, now.Add(-time.Hour), now.Add(time.Hour), false)
	if err != nil {
		t.Fatalf("oversized load failed: %v", err)
	}
	if malformed != 1 || len(rows) != 1 || rows[0].ID != validAfter {
		t.Fatalf("oversized handling wrong: malformed=%d rows=%+v", malformed, rows)
	}

	// 4) Panic inside stream.finish() still records stream_error=write_failed & error_kind=stream_failed to journal.
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"ok"},"done":true,"prompt_eval_count":5,"eval_count":2}`)
	}))
	defer model.Close()
	ps := testServer(t, &fakeStore{}, model.URL)
	rec := httptest.NewRecorder()
	pw := &panicOnDoneWriter{ResponseRecorder: rec}
	ps.routes().ServeHTTP(pw, streamRequest(testOrigin, signIn(ps, 1001), `{"message":"hi"}`))
	tid := rec.Header().Get("X-Trace-Id")
	rows, err = recent(ps.journal.dir, tid)
	if err != nil || len(rows) != 1 {
		t.Fatalf("missing trace after finish panic: %+v err=%v", rows, err)
	}
	if rows[0].StreamError != streamErrorWriteFailed || rows[0].ErrorKind != errorKindStreamFailed {
		t.Fatalf("expected stream_error=write_failed & error_kind=stream_failed on finish panic, got %+v", rows[0])
	}

	// 5) Scheduled prompt local admission busy defers with 0 traces, whereas admitted upstream 429 records busy trace.
	busyModel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(429)
	}))
	defer busyModel.Close()
	ss := testServer(t, &failingHistoryStore{}, busyModel.URL)
	if err := ss.admit(1001); err != nil {
		t.Fatal(err)
	}
	// While owner 1001 holds the slot, local admit rejects (deferring without writing a trace).
	if err := ss.admit(1001); !errors.Is(err, errBusy) {
		t.Fatalf("expected errBusy when slot held, got %v", err)
	}
	rows, err = recent(ss.journal.dir, "")
	if err != nil || len(rows) != 0 {
		t.Fatalf("local admission deferral must not write trace, got %d (%v)", len(rows), err)
	}
	ss.release(1001)
	// Once admitted, upstream 429 inside runScheduledPrompt writes a 429 busy trace.
	if err := ss.runScheduledPrompt(context.Background(), nil, 1001, schedRow{ID: randomID(), Conv: randomID(), NextRunAt: now}, "ping", now.Add(time.Hour), ""); err == nil {
		t.Fatal("expected error from 429 model")
	}
	rows, err = recent(ss.journal.dir, "")
	if err != nil || len(rows) != 1 || rows[0].Status != 429 || rows[0].ErrorKind != errorKindBusy {
		t.Fatalf("expected 429 busy trace after admission, got %+v err=%v", rows, err)
	}
}

func TestTraceMetricsDecodeTokPerSAndLegacyMissing(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	q := traceQuery{Window: "1h", From: now.Add(-time.Hour), To: now.Add(time.Second)}

	// 1) Pure legacy traces without eval_us must return decode_tok_per_s == nil (JSON null), never 0.
	legacyRows := []trace{{
		ID: randomID(), Start: now.Add(-5 * time.Minute), Status: 200, Duration: 2_000_000,
		Calls: []observe.Call{{
			Tier: "primary", Reason: "context", Duration: 1_800_000, Input: 100, Output: 60, Estimated: false, OK: true,
		}},
	}}
	legacyMetrics := computeTraceMetrics(legacyRows, 0, q, now)
	if legacyMetrics.Overview.Tokens.DecodeTokPerS != nil {
		t.Fatalf("expected nil decode_tok_per_s for legacy traces, got %v", *legacyMetrics.Overview.Tokens.DecodeTokPerS)
	}
	if len(legacyMetrics.Breakdowns.Tiers) != 1 || legacyMetrics.Breakdowns.Tiers[0].P95LoadUS != nil ||
		legacyMetrics.Breakdowns.Tiers[0].P95PromptEvalUS != nil || legacyMetrics.Breakdowns.Tiers[0].P95EvalUS != nil ||
		legacyMetrics.Breakdowns.Tiers[0].DecodeTokPerS != nil {
		t.Fatalf("legacy traces polluted tier breakdown: %+v", legacyMetrics.Breakdowns.Tiers)
	}

	// 2) Mixed window: legacy call without eval_us + two new calls with distinct eval_us/output_tokens:
	//    call A: 25 tok / 0.5s (50.0 tok/s)
	//    call B: 125 tok / 2.0s (62.5 tok/s)
	//    Weighted aggregate = (25 + 125) / (0.5 + 2.0) = 60.0 tok/s (NOT arithmetic mean 56.25).
	//    Legacy call must NOT dilute decode_tok_per_s or fill 0 into P95.
	mixedRows := append(legacyRows,
		trace{
			ID: randomID(), Start: now.Add(-3 * time.Minute), Status: 200, Duration: 1_500_000,
			Calls: []observe.Call{{
				Tier: "primary", Reason: "context", Duration: 1_400_000,
				LoadUS: 100_000, PromptEvalUS: 300_000, EvalUS: 500_000,
				Input: 200, Output: 25, Estimated: false, OK: true,
			}},
		},
		trace{
			ID: randomID(), Start: now.Add(-2 * time.Minute), Status: 200, Duration: 3_000_000,
			Calls: []observe.Call{{
				Tier: "primary", Reason: "context", Duration: 2_800_000,
				LoadUS: 250_000, PromptEvalUS: 450_000, EvalUS: 2_000_000,
				Input: 300, Output: 125, Estimated: false, OK: true,
			}},
		},
	)
	mixedMetrics := computeTraceMetrics(mixedRows, 0, q, now)
	if mixedMetrics.Overview.Tokens.DecodeTokPerS == nil || *mixedMetrics.Overview.Tokens.DecodeTokPerS != 60.0 {
		t.Fatalf("expected weighted decode_tok_per_s=60.0, got %+v", mixedMetrics.Overview.Tokens.DecodeTokPerS)
	}
	tier := mixedMetrics.Breakdowns.Tiers[0]
	if tier.P95LoadUS == nil || *tier.P95LoadUS != 250_000 ||
		tier.P95PromptEvalUS == nil || *tier.P95PromptEvalUS != 450_000 ||
		tier.P95EvalUS == nil || *tier.P95EvalUS != 2_000_000 ||
		tier.DecodeTokPerS == nil || *tier.DecodeTokPerS != 60.0 {
		t.Fatalf("unexpected mixed tier breakdown: %+v", tier)
	}
}
