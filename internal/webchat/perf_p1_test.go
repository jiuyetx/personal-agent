package webchat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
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
	cases := []struct {
		name  string
		draft string
	}{
		{
			name:  "short-10-rune-draft",
			draft: "让我先查一下你的记忆",
		},
		{
			name:  "medium-40-rune-draft",
			draft: "我先帮你查询一下最近的邮件和文件记录，请稍候片刻，我马上为你整理具体内容。",
		},
		{
			name:  "long-100-rune-draft",
			draft: "好的，我先帮你查询一下最近的邮件、历史对话、备忘录以及知识库里的所有相关文档记录，核对清楚各项背景信息与具体细节之后，再为你整理一份条理清晰、内容完整的最终答复，请稍候片刻，我马上为你检索并汇总结果。",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var round atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reqBody, _ := io.ReadAll(r.Body)
				if strings.Contains(string(reqBody), "你为私人助理") {
					fmt.Fprintln(w, `{"message":{"role":"assistant","content":"[]"},"done":true}`)
					return
				}
				n := round.Add(1)
				w.Header().Set("Content-Type", "application/x-ndjson")
				flusher, _ := w.(http.Flusher)
				switch n {
				case 1:
					// Stream draft char/chunk by chunk before emitting tool_calls.
					for _, r := range tc.draft {
						fmt.Fprintf(w, `{"message":{"role":"assistant","content":%q},"done":false}`+"\n", string(r))
					}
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
			defer s.shutdownBG()
			s.tools = true
			api := s.routes()
			token := signIn(s, 1001)

			// Exercise full SSE /v1/chat pipeline so streamProgress and DB commit are both verified.
			w := httptest.NewRecorder()
			api.ServeHTTP(w, streamRequest(testOrigin, token, `{"message":"我平时喜欢喝什么茶？帮我回忆一下","timeline":true}`))
			if w.Code != 200 {
				t.Fatalf("SSE chat failed: %d %s", w.Code, w.Body)
			}
			body := w.Body.String()
			var deltas strings.Builder
			sawToolStatus := false
			for block := range strings.SplitSeq(body, "\n\n") {
				if strings.HasPrefix(block, "event: status\n") && strings.Contains(block, `"stage":"tool"`) {
					sawToolStatus = true
				}
				if strings.HasPrefix(block, "event: delta\n") {
					_, data, _ := strings.Cut(block, "data: ")
					var payload struct {
						Text string `json:"text"`
					}
					if json.Unmarshal([]byte(data), &payload) == nil {
						deltas.WriteString(payload.Text)
					}
				}
			}
			if !sawToolStatus {
				t.Fatalf("tool progress status event was silenced by premature answering state: %s", body)
			}
			if strings.Contains(deltas.String(), "查询一下") || strings.Contains(deltas.String(), "查一下") || strings.Contains(deltas.String(), "忽略草稿") {
				t.Fatalf("tool_calls draft text leaked to SSE client: %q", deltas.String())
			}
			hist, err := db.history(t.Context(), 1001, timelineConversation(1001), 0)
			if err != nil || len(hist) != 1 {
				t.Fatalf("missing committed turn: %v %+v", err, hist)
			}
			if deltas.String() != hist[0].Answer {
				t.Fatalf("SSE/DB split detected!\nSSE: %q\nDB:  %q", deltas.String(), hist[0].Answer)
			}
			// [S2] Verify tool_calls round did not pollute TTFT with suppressed draft text.
			traces, err := recent(s.journal.dir, w.Header().Get("X-Trace-Id"))
			if err != nil || len(traces) != 1 || len(traces[0].Calls) < 2 {
				t.Fatalf("missing trace calls: %+v %v", traces, err)
			}
			if traces[0].Calls[0].TTFT != 0 {
				t.Fatalf("suppressed tool_calls draft polluted round-1 ttft_us=%d", traces[0].Calls[0].TTFT)
			}
			if traces[0].Calls[1].TTFT <= 0 {
				t.Fatalf("final streamed round missing ttft_us: %+v", traces[0].Calls[1])
			}
		})
	}
}

func TestToolPathLateToolCallsAfterEmitNeverSplitsSSEAndDB(t *testing.T) {
	// Adversarial worst case: model emits a >40-rune complete non-draft sentence
	// (so deltas already left over SSE), then unexpectedly emits tool_calls in a
	// later frame. The hard failsafe must abort with SSE error and commit 0 turns
	// rather than silently discarding emitted text and splitting SSE from DB.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"这是一段不包含任何工具过渡词的完整第一句正文内容，用来验证极端异常模型在已经发出正文后又突然调用工具时的保护机制。"},"done":false}`)
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"","tool_calls":[{"type":"function","function":{"name":"memory_search","arguments":{"query":"x"}}}]},"done":false}`)
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":""},"done":true}`)
	}))
	defer upstream.Close()

	db := newMemP0Store()
	s := testServer(t, db, upstream.URL)
	s.tools = true
	api := s.routes()
	token := signIn(s, 1001)

	w := httptest.NewRecorder()
	api.ServeHTTP(w, streamRequest(testOrigin, token, `{"message":"请解释一下内存对齐的原理","timeline":true}`))
	if !strings.Contains(w.Body.String(), "event: error") || strings.Contains(w.Body.String(), "event: done") {
		t.Fatalf("expected SSE error event instead of split done: %s", w.Body)
	}
	if _, err := db.history(t.Context(), 1001, timelineConversation(1001), 0); err != errMissing {
		t.Fatalf("mismatched turn must not be committed to DB: %v", err)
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
	linkLocal := netip.AddrFrom4([4]byte{169, 254, 169, 254}).String()
	for _, bad := range []string{
		"http://example.org/plain",
		"https://127.0.0.1/loopback",
		"https://localhost/loopback",
		"https://demo@example.org/userinfo",
		"https://example.org:8443/custom-port",
		"https://" + linkLocal + "/latest/meta-data/",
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

func TestToolPathCalendarGuardB2AdversarialPaths(t *testing.T) {
	const clean = "未查询到相关日程，请核对日历。"

	// (a) Generic non-calendar question with >40-rune safe intro followed by
	//     "以下是你的会议：\n09:30-10:30 张丽" OR "下午 15:00 和张丽开会。":
	//     neither dangling heading nor ghost meeting leaks, and tools.calendar_retry runs!
	for _, tc := range []struct {
		name   string
		chunks []string
	}{
		{
			name: "intro-plus-heading-plus-ghost-event",
			chunks: []string{
				"这是一段超过四十个字的普通文档背景介绍与要点总结内容，用来说明项目整体推进方向和核心目标。\n",
				"以下是你的会议：\n",
				"09:30-10:30 张丽\n",
			},
		},
		{
			name: "intro-plus-inline-ghost-meeting",
			chunks: []string{
				"这是一段超过四十个字的普通文档背景介绍与要点总结内容，用来说明项目整体推进方向和核心目标。\n",
				"下午 15:00 和张丽开会。",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var round atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := round.Add(1)
				if n == 1 {
					w.Header().Set("Content-Type", "application/x-ndjson")
					for i, c := range tc.chunks {
						fmt.Fprintf(w, `{"message":{"role":"assistant","content":%q},"done":%t}`+"\n", c, i == len(tc.chunks)-1)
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
			got, err := s.infer(t.Context(), tr, 1001, nil, nil, "帮我梳理这份文档的核心要点", "", func(delta string) error {
				streamed.WriteString(delta)
				return nil
			}, nil, false)
			if err != nil {
				t.Fatalf("infer failed: %v", err)
			}
			for _, forbidden := range []string{"以下是你的会议", "09:30", "15:00", "张丽"} {
				if strings.Contains(streamed.String(), forbidden) || strings.Contains(got, forbidden) {
					t.Fatalf("leaked %q in streamed=%q got=%q", forbidden, streamed.String(), got)
				}
			}
			if streamed.String() != got || !strings.Contains(got, clean) {
				t.Fatalf("expected clean retry appended with SSE==DB: streamed=%q got=%q", streamed.String(), got)
			}
			rawTrace, _ := json.Marshal(tr)
			if !strings.Contains(string(rawTrace), "tools.calendar_retry") {
				t.Fatalf("tools.calendar_retry was skipped: %s", rawTrace)
			}
		})
	}

	// (b) Calendar question where single-source google_calendar returns empty,
	//     then model hallucinates iPhone calendar / ghost meeting -> must buffer
	//     completely and run tools.calendar_retry with 0 leaked bytes.
	t.Run("single-source-empty-calendar-still-buffers-and-retries", func(t *testing.T) {
		var round atomic.Int32
		s := googleFixture(t, 1001, "calendar")
		s.googleApps.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"items":[]}`)),
				Header: http.Header{"Content-Type": {"application/json"}}}, nil
		})
		s.tools = true
		s.model.endpoint = "https://model.example"
		s.model.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			var req struct {
				Stream bool `json:"stream"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Stream {
				t.Errorf("calendar risk question must buffer (stream=false)")
			}
			n := round.Add(1)
			switch n {
			case 1:
				body := `{"message":{"role":"assistant","content":"","tool_calls":[{"type":"function","function":{"name":"google_calendar","arguments":{}}}]},"done":true}`
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			case 2:
				body := `{"message":{"role":"assistant","content":"经查询 iPhone 日历，今天 09:30 与张丽线上会议。"},"done":true}`
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			default:
				body := fmt.Sprintf(`{"message":{"role":"assistant","content":%q},"done":true}`, clean)
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			}
		})

		tr := &trace{ID: randomID(), Start: time.Now()}
		var streamed strings.Builder
		got, err := s.infer(t.Context(), tr, 1001, nil, nil, "给我一份今日简报", "", func(delta string) error {
			streamed.WriteString(delta)
			return nil
		}, nil, false)
		if err != nil || got != clean || streamed.String() != clean {
			t.Fatalf("single-source calendar retry failed: got=%q streamed=%q err=%v", got, streamed.String(), err)
		}
		if strings.Contains(streamed.String(), "iPhone") || strings.Contains(streamed.String(), "张丽") {
			t.Fatalf("hallucinated source/event leaked: %q", streamed.String())
		}
	})

	// (c) Token-by-token split heading "会"+"议"+"安"+"排"+"："+"\n"+"09:30-10:30 张丽"
	//     must not evade section detection.
	t.Run("char-by-char-split-calendar-heading", func(t *testing.T) {
		var round atomic.Int32
		tokens := []string{"会", "议", "安", "排", "：", "\n", "09", ":", "30", "-10:30", " 张丽"}
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := round.Add(1)
			if n == 1 {
				w.Header().Set("Content-Type", "application/x-ndjson")
				for i, tok := range tokens {
					fmt.Fprintf(w, `{"message":{"role":"assistant","content":%q},"done":%t}`+"\n", tok, i == len(tokens)-1)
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
		got, err := s.infer(t.Context(), tr, 1001, nil, nil, "帮我整理要点", "", func(delta string) error {
			streamed.WriteString(delta)
			return nil
		}, nil, false)
		if err != nil || got != clean || streamed.String() != clean {
			t.Fatalf("char-split heading bypassed guard: got=%q streamed=%q err=%v", got, streamed.String(), err)
		}
	})

	// (d) Past-tense question "昨天我们聊了什么？" containing line 1 yesterday meeting +
	//     line 2 "今天一切正常。" must buffer identically to non-streaming without truncating
	//     or falsely dropping the tail.
	t.Run("past-question-with-today-line-buffers-cleanly", func(t *testing.T) {
		var round atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Stream bool `json:"stream"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Stream {
				t.Errorf("past question must buffer (stream=false)")
			}
			n := round.Add(1)
			if n == 1 {
				fmt.Fprintln(w, `{"message":{"role":"assistant","content":"昨天 09:30-10:30 我们讨论了架构会议。\n今天一切正常。"},"done":true}`)
				return
			}
			fmt.Fprintln(w, `{"message":{"role":"assistant","content":"昨天我们讨论了架构设计，今天一切正常。"},"done":true}`)
		}))
		defer upstream.Close()

		db := newMemP0Store()
		s := testServer(t, db, upstream.URL)
		s.tools = true
		tr := &trace{ID: randomID(), Start: time.Now()}
		var streamed strings.Builder
		got, err := s.infer(t.Context(), tr, 1001, nil, nil, "昨天我们聊了什么？", "", func(delta string) error {
			streamed.WriteString(delta)
			return nil
		}, nil, false)
		const want = "昨天我们讨论了架构设计，今天一切正常。"
		if err != nil || got != want || streamed.String() != want {
			t.Fatalf("past question mishandled: got=%q streamed=%q err=%v", got, streamed.String(), err)
		}
	})

	// (e) Schedule capability questions ("关闭 App 后你还能给我发消息吗？" /
	//     "你能自己在后台跑任务吗？") must buffer (stream:false) and never leak false denials.
	t.Run("schedule-intent-questions-buffer-and-gate-denial", func(t *testing.T) {
		for _, q := range []string{"关闭 App 后你还能给我发消息吗？", "你能自己在后台跑任务吗？"} {
			if !scheduleIntentQuestion(q) {
				t.Fatalf("scheduleIntentQuestion missed %q", q)
			}
		}
		// Even on an unrelated question, toolStreamGate must hold a false schedule denial line.
		var emitted strings.Builder
		gate := newToolStreamGate("帮我看看方案", nil, true, func(delta string) error {
			emitted.WriteString(delta)
			return nil
		})
		_ = gate.onChunk("这是一段超过四十个字的普通分析导语内容，用来确认前面的安全正文可以正常流式发出给用户查看。\n")
		_ = gate.onChunk("我无法在后台自动运行定时任务，也不能主动发消息给你。\n")
		if strings.Contains(emitted.String(), "无法") || strings.Contains(emitted.String(), "定时任务") {
			t.Fatalf("schedule capability denial leaked through stream gate: %q", emitted.String())
		}
		if !gate.aborted {
			t.Fatal("expected stream gate to abort on schedule denial hazard")
		}
	})
}

// casGrantStore simulates PostgreSQL's optimistic CAS (revision + payload check)
// on google_connections so concurrent OAuth refresh races are faithfully tested.
type casGrantStore struct {
	mu        sync.Mutex
	records   map[int64][]grantRecord
	saves     int
	conflicts int
}

func (c *casGrantStore) connectionList(_ context.Context, owner int64, id string) ([]grantRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []grantRecord
	for _, rec := range c.records[owner] {
		if id == "" || rec.Account.ID == id {
			cp := rec
			if rec.Token != nil {
				tok := *rec.Token
				cp.Token = &tok
			}
			out = append(out, cp)
		}
	}
	return out, nil
}

func (c *casGrantStore) saveConnection(_ context.Context, owner int64, g grantRecord) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	list := c.records[owner]
	for i, existing := range list {
		if existing.Account.ID == g.Account.ID {
			if existing.revision != g.revision {
				c.conflicts++
				return errConflict
			}
			g.revision++
			tok := *g.Token
			g.Token = &tok
			list[i] = g
			c.records[owner] = list
			c.saves++
			return nil
		}
	}
	g.revision = 1
	c.records[owner] = append(list, g)
	c.saves++
	return nil
}

func (c *casGrantStore) deleteConnection(context.Context, int64, grantRecord) error { return nil }

func TestConcurrentGoogleToolsAndDigestExpiredTokenSingleRefresh(t *testing.T) {
	const owner = int64(1001)
	const gmailID = "00000000000000000000000000000001"
	const calID = "00000000000000000000000000000002"

	var gmailRefreshes, calRefreshes atomic.Int32
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		time.Sleep(25 * time.Millisecond) // widen race window
		if strings.Contains(string(body), "refresh-gmail") {
			gmailRefreshes.Add(1)
		} else if strings.Contains(string(body), "refresh-cal") {
			calRefreshes.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "fresh-access-token",
			"token_type":    "Bearer",
			"expires_in":    3600,
			"refresh_token": "kept-refresh",
		})
	}))
	defer tokenSrv.Close()

	grants := &casGrantStore{records: map[int64][]grantRecord{
		owner: {
			{
				Account:  linkedAccount{Kind: "gmail", ID: gmailID, Email: "me@gmail.com", Mode: "read"},
				Token:    &oauth2.Token{AccessToken: "expired-gmail", RefreshToken: "refresh-gmail", Expiry: time.Now().Add(-time.Hour)},
				Epoch:    "epoch-g",
				ClientID: "google-client",
				revision: 1,
			},
			{
				Account:  linkedAccount{Kind: "calendar", ID: calID, Email: "cal@gmail.com", Mode: "read"},
				Token:    &oauth2.Token{AccessToken: "expired-cal", RefreshToken: "refresh-cal", Expiry: time.Now().Add(-time.Hour)},
				Epoch:    "epoch-c",
				ClientID: "google-client",
				revision: 1,
			},
		},
	}}

	s := testServer(t, &fakeStore{}, "")
	s.googleApps = &googlePlugin{
		db:     grants,
		client: client(5 * time.Second),
		key:    []byte("0123456789abcdef0123456789abcdef"),
		config: oauth2.Config{
			ClientID: "google-client", ClientSecret: "secret",
			RedirectURL: testOrigin + googleCallbackPath,
			Endpoint:    oauth2.Endpoint{TokenURL: tokenSrv.URL},
		},
		flows: map[string]googleFlow{}, previews: map[string]mailPreview{}, active: map[int64]bool{}, watches: map[mailWatch]bool{},
	}

	var activeBodies, maxActiveBodies atomic.Int32
	s.googleApps.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == strings.TrimPrefix(tokenSrv.URL, "http://") {
			return http.DefaultTransport.RoundTrip(r)
		}
		if r.Header.Get("Authorization") != "Bearer fresh-access-token" {
			return &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader(`{"error":"unauthorized"}`))}, nil
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/gmail/v1/users/me/messages/"):
			id := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
			if r.URL.Query().Get("format") == "full" {
				cur := activeBodies.Add(1)
				for {
					prev := maxActiveBodies.Load()
					if cur <= prev || maxActiveBodies.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(20 * time.Millisecond)
				activeBodies.Add(-1)
			}
			body := fmt.Sprintf(`{"id":%q,"threadId":"t1","snippet":"Urgent action required","internalDate":"1735000000000","labelIds":["INBOX","UNREAD","IMPORTANT"],`+
				`"payload":{"mimeType":"text/plain","body":{"data":"Ym9keS0="},"headers":[{"name":"From","value":"boss@example.com"},{"name":"Subject","value":"Urgent %s"}]}}`, id, id)
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{"Content-Type": {"application/json"}}}, nil
		case strings.Contains(r.URL.Path, "/gmail/v1/users/me/messages"):
			body := `{"messages":[{"id":"aa01"},{"id":"aa02"},{"id":"aa03"},{"id":"aa04"}],"resultSizeEstimate":4}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{"Content-Type": {"application/json"}}}, nil
		case strings.Contains(r.URL.Path, "/calendar/v3/calendars/primary/events"):
			body := `{"items":[{"id":"e1","summary":"Team sync","start":{"dateTime":"2026-12-28T14:00:00+08:00"},"end":{"dateTime":"2026-12-28T15:00:00+08:00"}}]}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{"Content-Type": {"application/json"}}}, nil
		default:
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
	})

	// (a) Same-round concurrent invocation of 3 Google read-only tools (2 on the SAME
	//     expired Gmail account + 1 on expired Calendar account):
	//     must issue exactly 1 refresh per account, 0 errConflict, all 3 succeed!
	s.tools = true
	var round atomic.Int32
	s.model.endpoint = "https://model.example"
	s.model.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		n := round.Add(1)
		if n == 1 {
			body := `{"message":{"role":"assistant","content":"","tool_calls":[` +
				`{"type":"function","function":{"name":"gmail_search","arguments":{"query":"is:unread"}}},` +
				`{"type":"function","function":{"name":"gmail_read","arguments":{"id":"aa01"}}},` +
				`{"type":"function","function":{"name":"google_calendar","arguments":{}}}` +
				`]},"done":true}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		var req struct {
			Messages []message `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		for _, m := range req.Messages {
			if m.Role == "tool" && strings.HasPrefix(m.Content, "error:") {
				t.Errorf("concurrent Google tool %s failed: %s", m.ToolName, m.Content)
			}
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"message":{"role":"assistant","content":"全部并发工具均成功完成。"},"done":true}`))}, nil
	})
	tr := &trace{ID: randomID(), Start: time.Now()}
	if got, err := s.infer(t.Context(), tr, owner, nil, nil, "帮我查看邮箱并整理信息", "", nil, nil, false); err != nil || !strings.Contains(got, "成功") {
		t.Fatalf("concurrent expired-token tools failed: got=%q err=%v", got, err)
	}
	if gmailRefreshes.Load() != 1 || calRefreshes.Load() != 1 {
		t.Fatalf("expected exactly 1 OAuth refresh per account, got gmail=%d cal=%d", gmailRefreshes.Load(), calRefreshes.Load())
	}
	grants.mu.Lock()
	conflicts := grants.conflicts
	grants.mu.Unlock()
	if conflicts != 0 {
		t.Fatalf("expected 0 CAS conflicts on concurrent refresh, got %d", conflicts)
	}

	// (b) Re-expire Gmail token and run gmailDigest with 4 high-priority emails:
	//     must refresh only once, fetch 4 bodies concurrently in order, 0 conflicts!
	grants.mu.Lock()
	grants.records[owner][0].Token.Expiry = time.Now().Add(-time.Hour)
	grants.records[owner][0].Token.AccessToken = "expired-again"
	grants.records[owner][0].Token.RefreshToken = "refresh-gmail"
	grants.mu.Unlock()
	gmailRefreshes.Store(0)
	maxActiveBodies.Store(0)

	digest, err := s.gmailDigest(t.Context(), owner, gmailDigestArgs{Hours: 24})
	if err != nil {
		t.Fatalf("gmailDigest failed on expired token: %v", err)
	}
	if gmailRefreshes.Load() != 1 {
		t.Fatalf("gmailDigest triggered %d OAuth refreshes, want 1", gmailRefreshes.Load())
	}
	if maxActiveBodies.Load() < 2 {
		t.Fatalf("expected concurrent full-body fetch in gmailDigest, maxActive=%d", maxActiveBodies.Load())
	}
	// Verify all 4 high-priority items present in original order with excerpts.
	idx1, idx2, idx3, idx4 := strings.Index(digest, "aa01"), strings.Index(digest, "aa02"), strings.Index(digest, "aa03"), strings.Index(digest, "aa04")
	if idx1 < 0 || idx2 <= idx1 || idx3 <= idx2 || idx4 <= idx3 || strings.Count(digest, "excerpt: body-") != 4 {
		t.Fatalf("gmailDigest order or excerpts wrong:\n%s", digest)
	}
}

func TestGmailFullBodiesRecoversPanicInWorker(t *testing.T) {
	c := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/aa02") {
			panic("synthetic transport panic")
		}
		body := `{"id":"aa01","snippet":"ok","labelIds":["INBOX"],"payload":{"mimeType":"text/plain","body":{"data":"Ym9keQ=="}}}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{"Content-Type": {"application/json"}}}, nil
	})}
	api, err := gmail.NewService(t.Context(), option.WithEndpoint("http://gmail.example"), option.WithHTTPClient(c))
	if err != nil {
		t.Fatal(err)
	}
	rows, errs := (mailbox{api: api, owner: 1001}).mailFullRows(t.Context(), []string{"aa01", "aa02"})
	if errs[0] != nil || rows[0].ID != "aa01" || errs[1] == nil {
		t.Fatalf("expected panic isolated to item 1: rows=%+v errs=%v", rows, errs)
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
