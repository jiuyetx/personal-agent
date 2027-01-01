package webchat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gmail "google.golang.org/api/gmail/v1"
	"google.golang.org/api/option"
)

func TestToolPathTrueStreamingAndTimings(t *testing.T) {
	firstDeltaReceived := make(chan struct{})
	var closeOnce sync.Once
	var sawStreamTrue atomic.Bool

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Stream bool         `json:"stream"`
			Tools  []ollamaTool `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(400)
			return
		}
		if req.Stream && len(req.Tools) > 0 {
			sawStreamTrue.Store(true)
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		flusher, _ := w.(http.Flusher)
		chunk1 := "这是一段在工具路径下实时流式输出的回答，先输出足够长度的首段正文内容以通过安全前瞻门禁。"
		fmt.Fprintf(w, `{"message":{"role":"assistant","content":%q},"done":false}`+"\n", chunk1)
		if flusher != nil {
			flusher.Flush()
		}
		// Block chunk 2 until the client has ALREADY received chunk 1!
		select {
		case <-firstDeltaReceived:
		case <-time.After(3 * time.Second):
			t.Errorf("client never received streamed delta before completion")
			return
		case <-r.Context().Done():
			return
		}
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"这是随后流式到达的第二段正文。"},"done":false}`)
		if flusher != nil {
			flusher.Flush()
		}
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":""},"done":true,"prompt_eval_count":80,"eval_count":40,"load_duration":50000000,"prompt_eval_duration":120000000,"eval_duration":240000000}`)
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer upstream.Close()

	db := newMemP0Store()
	s := testServer(t, db, upstream.URL)
	s.tools = true

	tr := &trace{ID: randomID(), Start: time.Now()}
	var deltas []string
	emit := func(delta string) error {
		deltas = append(deltas, delta)
		if tr.FirstAnswer == 0 && strings.TrimSpace(delta) != "" {
			tr.FirstAnswer = max(1, time.Since(tr.Start).Microseconds())
		}
		closeOnce.Do(func() { close(firstDeltaReceived) })
		return nil
	}

	got, err := s.infer(t.Context(), tr, 1001, nil, nil, "请详细解释一下 Go 语言的接口实现机制和设计哲学", "", emit, nil, false)
	if err != nil {
		t.Fatalf("infer failed: %v", err)
	}
	if !sawStreamTrue.Load() {
		t.Fatal("tool path did not send stream:true with tools")
	}
	if len(deltas) < 2 {
		t.Fatalf("expected true multi-chunk streaming, got %d deltas: %q", len(deltas), deltas)
	}
	if strings.Join(deltas, "") != got {
		t.Fatalf("streamed text != returned answer: %q vs %q", strings.Join(deltas, ""), got)
	}
	if tr.FirstAnswer <= 0 {
		t.Fatalf("first_answer_us not recorded: %+v", tr)
	}
	if len(tr.Calls) != 1 || tr.Calls[0].TTFT <= 0 {
		t.Fatalf("model ttft_us not recorded: %+v", tr.Calls)
	}
	if tr.FirstAnswer < tr.Calls[0].TTFT {
		t.Fatalf("first_answer_us (%d) < model ttft_us (%d)", tr.FirstAnswer, tr.Calls[0].TTFT)
	}
	if tr.Calls[0].LoadUS != 50_000 || tr.Calls[0].PromptEvalUS != 120_000 || tr.Calls[0].EvalUS != 240_000 {
		t.Fatalf("ollama breakdown timings missing: %+v", tr.Calls[0])
	}
}

func TestToolPathNeverLeaksToolCallDraftText(t *testing.T) {
	var round atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := round.Add(1)
		w.Header().Set("Content-Type", "application/x-ndjson")
		flusher, _ := w.(http.Flusher)
		switch n {
		case 1:
			// Frame 1 emits short draft narration; Frame 2 emits tool_calls.
			fmt.Fprintln(w, `{"message":{"role":"assistant","content":"让我先查一下你的记忆"},"done":false}`)
			if flusher != nil {
				flusher.Flush()
			}
			fmt.Fprintln(w, `{"message":{"role":"assistant","content":"忽略草稿","tool_calls":[{"type":"function","function":{"name":"memory_search","arguments":{"query":"茶"}}}]},"done":false}`)
			fmt.Fprintln(w, `{"message":{"role":"assistant","content":""},"done":true,"prompt_eval_count":20,"eval_count":10}`)
		case 2:
			fmt.Fprintln(w, `{"message":{"role":"assistant","content":"根据你的历史记忆记录，你平时最喜欢喝清香型的绿茶，尤其是龙井和碧螺春。"},"done":false}`)
			fmt.Fprintln(w, `{"message":{"role":"assistant","content":"需要我帮你整理冲泡建议吗？"},"done":true,"prompt_eval_count":30,"eval_count":20}`)
		default:
			t.Errorf("unexpected model round %d", n)
		}
	}))
	defer upstream.Close()

	db := newMemP0Store()
	_, _ = db.addMemory(t.Context(), 1001, "喜欢绿茶", "")
	s := testServer(t, db, upstream.URL)
	s.tools = true

	tr := &trace{ID: randomID(), Start: time.Now()}
	var streamed strings.Builder
	emit := func(delta string) error {
		streamed.WriteString(delta)
		return nil
	}
	got, err := s.infer(t.Context(), tr, 1001, nil, nil, "我平时喜欢喝什么茶？帮我回忆一下", "", emit, nil, false)
	if err != nil {
		t.Fatalf("infer failed: %v", err)
	}
	if strings.Contains(streamed.String(), "让我先查一下") || strings.Contains(streamed.String(), "忽略草稿") {
		t.Fatalf("tool_calls draft text leaked to client: %q", streamed.String())
	}
	if streamed.String() != got || !strings.Contains(got, "绿茶") {
		t.Fatalf("unexpected final answer: streamed=%q got=%q", streamed.String(), got)
	}
}

func TestToolPathCalendarGuardBlocksHallucinationOnBriefingAndGenericQuestions(t *testing.T) {
	const ghost = "09:30-10:30 与张丽线上会议"
	const clean = "未查询到相关日程，请先连接或核对日历。"

	for _, tc := range []struct {
		name           string
		question       string
		chunk1         string
		chunk2         string
		wantStreamInit bool
	}{
		{
			name:           "daily briefing without calendar tool",
			question:       "给我一份今日简报",
			chunk1:         "今日重点如下：",
			chunk2:         "\n- " + ghost,
			wantStreamInit: false,
		},
		{
			name:           "upcoming period question without calendar tool",
			question:       "帮我梳理一下接下来的工作思路",
			chunk1:         "好的，这里有一条 ",
			chunk2:         ghost + " 需要你留意。",
			wantStreamInit: false,
		},
		{
			name:           "generic question unexpectedly hallucinating schedule",
			question:       "帮我总结这份文档的核心要点",
			chunk1:         "好的，这里有一条 ",
			chunk2:         ghost + " 需要你留意。",
			wantStreamInit: true,
		},
		{
			name:           "generic question with split clock digits across chunks",
			question:       "帮我总结要点",
			chunk1:         "请注意 09",
			chunk2:         ":30 会议讨论项目进展。",
			wantStreamInit: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var round atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Stream bool `json:"stream"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				n := round.Add(1)
				if n == 1 && req.Stream != tc.wantStreamInit {
					t.Errorf("round 1 stream=%v, want %v", req.Stream, tc.wantStreamInit)
				}
				if n == 2 && req.Stream {
					t.Errorf("calendar retry round must buffer (stream=false)")
				}
				flusher, _ := w.(http.Flusher)
				if n == 1 {
					if req.Stream {
						w.Header().Set("Content-Type", "application/x-ndjson")
						fmt.Fprintf(w, `{"message":{"role":"assistant","content":%q},"done":false}`+"\n", tc.chunk1)
						if flusher != nil {
							flusher.Flush()
						}
						fmt.Fprintf(w, `{"message":{"role":"assistant","content":%q},"done":true}`+"\n", tc.chunk2)
					} else {
						fmt.Fprintf(w, `{"message":{"role":"assistant","content":%q},"done":true}`+"\n", tc.chunk1+tc.chunk2)
					}
					return
				}
				fmt.Fprintf(w, `{"message":{"role":"assistant","content":%q},"done":true}`+"\n", clean)
			}))
			defer upstream.Close()

			db := newMemP0Store()
			s := testServer(t, db, upstream.URL)
			s.tools = true

			tr := &trace{ID: randomID(), Start: time.Now()}
			var streamed strings.Builder
			got, err := s.infer(t.Context(), tr, 1001, nil, nil, tc.question, "", func(delta string) error {
				streamed.WriteString(delta)
				return nil
			}, nil, false)
			if err != nil {
				t.Fatalf("infer failed: %v", err)
			}
			if strings.Contains(streamed.String(), "09:30") || strings.Contains(streamed.String(), "张丽") {
				t.Fatalf("unverified schedule leaked to SSE stream: %q", streamed.String())
			}
			if got != clean || streamed.String() != clean {
				t.Fatalf("expected clean retried answer %q, got=%q streamed=%q", clean, got, streamed.String())
			}
			if round.Load() != 2 {
				t.Fatalf("expected calendar retry round, got %d rounds", round.Load())
			}
		})
	}
}

func TestWebchatConcurrentAllowlistExcludesDeviceAndWriteTools(t *testing.T) {
	s := googleFixture(t, 1001, "gmail", "calendar")
	tr := &trace{ID: randomID(), Start: time.Now()}
	tools := append(s.agentTools(1001, randomID(), true), s.deviceTools(tr, 1001, func(string, any) error { return nil })...)
	markConcurrentReadOnly(tools)

	seen := map[string]bool{}
	for _, tool := range tools {
		seen[tool.Name] = true
		if deviceToolNames[tool.Name] && tool.Concurrent {
			t.Fatalf("device roundtrip tool %s must NEVER be marked concurrent", tool.Name)
		}
		if !tool.ReadOnly && tool.Concurrent {
			t.Fatalf("write/non-readonly tool %s must NEVER be marked concurrent", tool.Name)
		}
	}
	for _, want := range []string{"memory_search", "conversation_search", "google_accounts", "gmail_search", "gmail_read", "gmail_digest", "google_calendar"} {
		if !seen[want] {
			t.Fatalf("missing expected allowlisted tool %s", want)
		}
	}
}

func TestGmailConcurrentFullBodiesOrderAndTolerance(t *testing.T) {
	entered := make(chan string, 4)
	release := make(chan struct{})
	var active, maxActive atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
		if id == "bad2" {
			w.WriteHeader(500)
			return
		}
		cur := active.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		entered <- id
		<-release
		active.Add(-1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":       id,
			"snippet":  "snippet-" + id,
			"labelIds": []string{"INBOX"},
			"payload": map[string]any{
				"mimeType": "text/plain",
				"body":     map[string]any{"data": "Ym9keS0" + "="}, // valid base64url
				"headers": []map[string]string{
					{"name": "From", "value": "sender@example.test"},
					{"name": "Subject", "value": "subj-" + id},
				},
			},
		})
	}))
	defer srv.Close()

	api, err := gmail.NewService(t.Context(), option.WithEndpoint(srv.URL), option.WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	b := mailbox{api: api, owner: 1001}
	ids := []string{"aa01", "bad2", "aa03", "aa04"}

	var rows []mailRow
	var errs []error
	done := make(chan struct{})
	go func() {
		rows, errs = b.mailFullRows(t.Context(), ids)
		close(done)
	}()
	for i := 0; i < 3; i++ {
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatalf("only %d/3 concurrent gmail fetches entered", i)
		}
	}
	close(release)
	<-done

	if maxActive.Load() < 2 {
		t.Fatalf("expected concurrent gmail full-body fetch, maxActive=%d", maxActive.Load())
	}
	if len(rows) != 4 || errs[0] != nil || errs[1] == nil || errs[2] != nil || errs[3] != nil {
		t.Fatalf("unexpected error isolation: errs=%v", errs)
	}
	if rows[0].ID != "aa01" || rows[2].ID != "aa03" || rows[3].ID != "aa04" {
		t.Fatalf("original order not preserved: %+v", rows)
	}
}

func TestInterestLinksConcurrentOrderAndSSRFGuards(t *testing.T) {
	// 1) Concurrent batch preserves exact order and caps concurrency at 4.
	links := []string{
		"https://example.org/1", "https://example.org/2", "https://example.org/3",
		"https://example.org/4", "https://example.org/5", "https://example.org/6",
	}
	var active, maxActive atomic.Int32
	results := checkInterestLinksBatch(t.Context(), links, func(_ context.Context, raw string) bool {
		cur := active.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
		active.Add(-1)
		return !strings.HasSuffix(raw, "/2") && !strings.HasSuffix(raw, "/5")
	})
	if maxActive.Load() < 2 || maxActive.Load() > interestLinkConcurrency {
		t.Fatalf("expected concurrency in [2,%d], got %d", interestLinkConcurrency, maxActive.Load())
	}
	want := []bool{true, false, true, true, false, true}
	for i := range want {
		if results[i] != want[i] {
			t.Fatalf("index %d: got %v want %v", i, results[i], want[i])
		}
	}

	// 2) SSRF / scheme / port / userinfo / private-IP guardrails stay intact with batch client.
	ctx, closeClient := withInterestLinkClient(t.Context())
	defer closeClient()
	for _, bad := range []string{
		"http://example.org/plain",
		"https://127.0.0.1/loopback",
		"https://localhost/loopback",
		"https://user:pass@example.org/creds",
		"https://example.org:8443/custom-port",
		"https://169.254.169.254/latest/meta-data/",
	} {
		if interestPublicLink(ctx, bad) {
			t.Fatalf("unsafe link accepted: %s", bad)
		}
	}
	// 3) Batch client rejects 3xx redirects without following them.
	redirSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1/secret", http.StatusFound)
	}))
	defer redirSrv.Close()
	c, closeC := newInterestLinkClient()
	defer closeC()
	if c.CheckRedirect == nil || c.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("interest link client must refuse redirects with ErrUseLastResponse")
	}
	// 4) Cancelled context immediately stops interestPublicLink.
	cancelledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if interestPublicLink(cancelledCtx, "https://example.org/cancelled") {
		t.Fatal("cancelled context should not succeed")
	}
}

func TestToolPathVerifiedCalendarStreamsAndCatchesWrongSource(t *testing.T) {
	// 1) After google_calendar succeeds, a multi-line verified reply streams live!
	firstLineSeen := make(chan struct{})
	var closeFirst sync.Once
	var round atomic.Int32
	s := googleFixture(t, 1001, "calendar")
	fakeGoogleAPI(t, s)
	s.tools = true
	s.model.endpoint = "https://model.example"
	s.model.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		n := round.Add(1)
		if n == 1 {
			body := `{"message":{"role":"assistant","content":"","tool_calls":[{"type":"function","function":{"name":"google_calendar","arguments":{}}}]},"done":true}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		pr, pw := io.Pipe()
		go func() {
			defer pw.Close()
			fmt.Fprintln(pw, `{"message":{"role":"assistant","content":"经查询 Google 日历，为你整理今天的详细日程安排和注意事项如下：\n"},"done":false}`)
			select {
			case <-firstLineSeen:
			case <-time.After(3 * time.Second):
				t.Errorf("verified calendar line did not stream before completion")
				return
			}
			fmt.Fprintln(pw, `{"message":{"role":"assistant","content":"- 14:00 Team sync 会议，请提前五分钟进入会议室准备资料。\n"},"done":false}`)
			fmt.Fprintln(pw, `{"message":{"role":"assistant","content":""},"done":true,"prompt_eval_count":40,"eval_count":25}`)
		}()
		return &http.Response{StatusCode: 200, Body: pr}, nil
	})

	tr := &trace{ID: randomID(), Start: time.Now()}
	var deltas []string
	got, err := s.infer(t.Context(), tr, 1001, nil, nil, "给我一份今日简报", "", func(delta string) error {
		deltas = append(deltas, delta)
		closeFirst.Do(func() { close(firstLineSeen) })
		return nil
	}, nil, false)
	if err != nil {
		t.Fatalf("verified calendar stream failed: %v", err)
	}
	if len(deltas) < 2 || strings.Join(deltas, "") != got || !strings.Contains(got, "14:00 Team sync") {
		t.Fatalf("expected multi-chunk verified calendar stream: deltas=%q got=%q", deltas, got)
	}
}

func TestInferToolsConcurrentReadOnlyExecutionRaceFree(t *testing.T) {
	s := googleFixture(t, 1001, "gmail", "calendar")
	fakeGoogleAPI(t, s)
	s.tools = true
	_, _ = s.store.addMemory(t.Context(), 1001, "喜欢乌龙茶", "")

	var round atomic.Int32
	s.model.endpoint = "https://model.example"
	s.model.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		n := round.Add(1)
		if n == 1 {
			body := `{"message":{"role":"assistant","content":"","tool_calls":[` +
				`{"type":"function","function":{"name":"memory_search","arguments":{"query":"茶"}}},` +
				`{"type":"function","function":{"name":"google_accounts","arguments":{}}},` +
				`{"type":"function","function":{"name":"conversation_search","arguments":{"query":"茶"}}}` +
				`]},"done":true}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		body := `{"message":{"role":"assistant","content":"已并行查询记忆、账号与历史会话，结果正常。"},"done":true}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})

	tr := &trace{ID: randomID(), Start: time.Now()}
	var streamed strings.Builder
	got, err := s.infer(t.Context(), tr, 1001, nil, nil, "帮我同时查看记忆和已连接的账号信息", "", func(delta string) error {
		streamed.WriteString(delta)
		return nil
	}, nil, true)
	if err != nil || got != streamed.String() || !strings.Contains(got, "结果正常") {
		t.Fatalf("concurrent tool infer failed: got=%q streamed=%q err=%v", got, streamed.String(), err)
	}
	spanCount := 0
	for _, sp := range tr.Spans {
		if strings.HasPrefix(sp.Stage, "tool.") {
			spanCount++
		}
	}
	if spanCount != 3 {
		t.Fatalf("expected 3 traced tool spans, got %d (%+v)", spanCount, tr.Spans)
	}
}

func TestWorkflowChainCapWakeupAndGracefulShutdown(t *testing.T) {
	// 1) Multi-step chain runs immediately until done (<100ms), and caps at 8 steps
	//    per cycle with yield callback so other workflows are never starved.
	remaining := 11
	yielded := 0
	start := time.Now()
	firstRun := runWorkflowChain(t.Context(), maxWorkflowStepsPerTurn, func(context.Context) (bool, bool) {
		if remaining <= 0 {
			return false, false
		}
		remaining--
		return true, remaining > 0
	}, func() { yielded++ })
	if firstRun != maxWorkflowStepsPerTurn || remaining != 3 || yielded != 1 {
		t.Fatalf("cap/yield mismatch: firstRun=%d remaining=%d yielded=%d", firstRun, remaining, yielded)
	}
	secondRun := runWorkflowChain(t.Context(), maxWorkflowStepsPerTurn, func(context.Context) (bool, bool) {
		if remaining <= 0 {
			return false, false
		}
		remaining--
		return true, remaining > 0
	}, func() { yielded++ })
	if secondRun != 3 || remaining != 0 || yielded != 1 || time.Since(start) > 300*time.Millisecond {
		t.Fatalf("second chain failed: secondRun=%d remaining=%d yielded=%d elapsed=%v", secondRun, remaining, yielded, time.Since(start))
	}

	// 2) Non-blocking workflowWake wakes loop immediately even with a 10s ticker,
	//    and exits cleanly without leaking goroutines on context cancel.
	baseGoroutines := runtime.NumGoroutine()
	s := &server{workflowWake: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(t.Context())
	ticked := make(chan struct{}, 4)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.runWorkflowLoop(ctx, 10*time.Second, func(context.Context) {
			select {
			case ticked <- struct{}{}:
			default:
			}
		})
	}()

	wakeStart := time.Now()
	// Multiple rapid wakeups must never block even when channel buffer is 1.
	s.wakeWorkflowWorker()
	s.wakeWorkflowWorker()
	select {
	case <-ticked:
	case <-time.After(500 * time.Millisecond):
		cancel()
		t.Fatal("workflowWake did not wake worker promptly")
	}
	if elapsed := time.Since(wakeStart); elapsed > 300*time.Millisecond {
		cancel()
		t.Fatalf("wakeup took too long: %v", elapsed)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("workflow worker did not exit cleanly on shutdown")
	}
	deadline := time.Now().Add(time.Second)
	for runtime.NumGoroutine() > baseGoroutines+3 && time.Now().Before(deadline) {
		runtime.Gosched()
		time.Sleep(10 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > baseGoroutines+3 {
		t.Fatalf("possible goroutine leak: before=%d after=%d", baseGoroutines, after)
	}
}

func TestAsyncSuggestionsDeleteRecreateFingerprintPreventsCrossTalk(t *testing.T) {
	const oldAnswer = "这是一条来自即将被删除的旧时间线会话的长回答，用来触发异步后续建议的生成任务并停留在途窗口内。"
	const newAnswer = "这是用户删除会话并重建时间线后的全新第一条长回答，内容与旧会话完全不同。"
	const staleSugg = `[{"kind":"plan","title":"旧会话的过期建议一"},{"kind":"review","title":"旧会话的过期建议二"}]`
	const freshSugg = `[{"kind":"plan","title":"新会话的正确建议一"},{"kind":"review","title":"新会话的正确建议二"}]`

	suggStarted := make(chan struct{}, 2)
	releaseStale := make(chan struct{})
	var suggCalls atomic.Int32

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		text := string(body)
		if strings.Contains(text, "你为私人助理") {
			call := suggCalls.Add(1)
			if call == 1 {
				suggStarted <- struct{}{}
				<-releaseStale
				_ = json.NewEncoder(w).Encode(map[string]any{
					"message": map[string]string{"role": "assistant", "content": staleSugg},
					"done":    true,
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"message": map[string]string{"role": "assistant", "content": freshSugg},
				"done":    true,
			})
			return
		}
		reply := oldAnswer
		if strings.Contains(text, "全新话题") {
			reply = newAnswer
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"message": map[string]string{"role": "assistant", "content": reply},
			"done":    true,
		})
	}))
	defer upstream.Close()

	db := newMemP0Store()
	s := testServer(t, db, upstream.URL)
	api := s.routes()
	token := signIn(s, 1001)
	conv := timelineConversation(1001)

	// 1) Old timeline turn 1 commits and spawns an in-flight async suggestion job.
	if w := request(api, "POST", "/v1/chat", `{"message":"旧话题","timeline":true}`, token); w.Code != 200 {
		t.Fatalf("old turn failed: %d %s", w.Code, w.Body)
	}
	select {
	case <-suggStarted:
	case <-time.After(2 * time.Second):
		close(releaseStale)
		t.Fatal("old async suggestion did not start")
	}

	// 2) While old rev-1 suggestion is in flight, user deletes the timeline conversation
	//    and immediately creates a new rev-1 turn on the same deterministic conv ID!
	if w := request(api, "DELETE", "/v1/conversations/"+conv, "", token); w.Code != 204 {
		close(releaseStale)
		t.Fatalf("delete timeline failed: %d %s", w.Code, w.Body)
	}
	if w := request(api, "POST", "/v1/chat", `{"message":"全新话题","timeline":true}`, token); w.Code != 200 {
		close(releaseStale)
		t.Fatalf("recreated turn failed: %d %s", w.Code, w.Body)
	}

	// 3) Release old suggestion: even though expectedRevision==1 matches current rev==1,
	//    the SHA-256 content fingerprint MUST reject it so stale suggestions never cross-talk!
	close(releaseStale)
	s.bgWG.Wait()

	db.mu.Lock()
	note := db.notes[memKey(1001, conv)]
	db.mu.Unlock()
	if note.SuggestionsRevision != 0 || len(note.PendingSuggestions) != 0 {
		t.Fatalf("stale suggestion leaked onto recreated rev 1: %+v", note)
	}
}
