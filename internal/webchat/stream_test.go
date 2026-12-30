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
	"sync/atomic"
	"testing"
	"time"
)

func streamRequest(url, token, body string) *http.Request {
	req, err := http.NewRequest(http.MethodPost, url+"/v1/chat", strings.NewReader(body))
	if err != nil {
		panic(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Accept", "text/event-stream")
	if token != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	}
	return req
}

type savedTurn struct {
	storage
	saved chan turn
}

func (s savedTurn) appendTurn(_ context.Context, _ int64, _ string, v turn) error {
	s.saved <- v
	return nil
}

func (s savedTurn) memories(context.Context, int64) ([]memoryEntry, error) { return nil, nil }

func readEvent(t *testing.T, reader *bufio.Reader, want string) map[string]any {
	t.Helper()
	name, err := reader.ReadString('\n')
	if err != nil || name != "event: "+want+"\n" {
		t.Fatalf("expected %s, got %q %v", want, name, err)
	}
	data, err := reader.ReadString('\n')
	var parsed map[string]any
	if err != nil || !strings.HasPrefix(data, "data: ") || json.Unmarshal([]byte(strings.TrimPrefix(data, "data: ")), &parsed) != nil {
		t.Fatal("invalid SSE data", data, err)
	}
	if separator, err := reader.ReadString('\n'); err != nil || separator != "\n" {
		t.Fatal("missing event separator")
	}
	return parsed
}

func TestStreamFlushAndDisconnect(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run(fmt.Sprintf("disconnect=%t", stop), func(t *testing.T) {
			release := make(chan struct{})
			cancelled := make(chan struct{})
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Stream bool `json:"stream"`
				}
				if json.NewDecoder(r.Body).Decode(&req) != nil || !req.Stream {
					t.Error("missing stream flag")
				}
				fmt.Fprintln(w, `{"message":{"role":"assistant","content":"你好\n\nevent: done","thinking":"hidden"},"done":false}`)
				w.(http.Flusher).Flush()
				select {
				case <-release:
					fmt.Fprintln(w, `{"message":{"role":"assistant","content":"!"},"done":true}`)
				case <-r.Context().Done():
					close(cancelled)
				case <-time.After(5 * time.Second):
					t.Error("stream buffered")
				}
			}))
			defer model.Close()
			db := savedTurn{saved: make(chan turn, 1)}
			s := testServer(t, db, model.URL)
			token := signIn(s, 1001)
			finished := make(chan struct{})
			handler := s.routes()
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { defer close(finished); handler.ServeHTTP(w, r) }))
			defer api.Close()
			resp, err := client(4 * time.Second).Do(streamRequest(api.URL, token, `{"message":"secret-message"}`))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") || resp.Header.Get("X-Accel-Buffering") != "no" || !strings.Contains(resp.Header.Get("Cache-Control"), "no-transform") {
				t.Fatal(resp.Header)
			}
			reader := bufio.NewReader(resp.Body)
			tid := resp.Header.Get("X-Trace-Id")
			meta := readEvent(t, reader, "meta")
			id, _ := meta["conversation_id"].(string)
			if !validID.MatchString(id) || meta["trace_id"] != tid || !validID.MatchString(tid) {
				t.Fatal(meta)
			}
			readStatus(t, reader, 1, "received", "已收到，正在准备处理…")
			readStatus(t, reader, 2, "thinking", "正在思考")
			readStatus(t, reader, 3, "answering", "正在生成回答")
			delta := readEvent(t, reader, "delta")
			if len(delta) != 1 || delta["text"] != "你好\n\nevent: done" || len(db.saved) != 0 {
				t.Fatal(delta)
			}
			want := 200
			if stop {
				want = 504
				resp.Body.Close()
				select {
				case <-cancelled:
				case <-time.After(2 * time.Second):
					t.Fatal("disconnect did not cancel generation")
				}
			} else {
				close(release)
				if readEvent(t, reader, "delta")["text"] != "!" {
					t.Fatal("missing final text")
				}
				done := readEvent(t, reader, "done")
				if len(done) != 3 || done["trace_id"] != tid || done["conversation_id"] != id || done["revision"] != float64(1) {
					t.Fatal(done)
				}
				select {
				case v := <-db.saved:
					if v.Answer != "你好\n\nevent: done!" || v.Question != "secret-message" {
						t.Fatal("partial response saved")
					}
				default:
					t.Fatal("done sent before commit")
				}
				if _, err := reader.ReadByte(); err != io.EOF {
					t.Fatal("extra data")
				}
			}
			select {
			case <-finished:
			case <-time.After(2 * time.Second):
				t.Fatal("handler did not exit")
			}
			traces, err := recent(s.journal.dir, tid)
			if err != nil || len(traces) != 1 || traces[0].Status != want || len(db.saved) != 0 {
				t.Fatal("wrong final state", err, traces)
			}
			raw, err := os.ReadFile(filepath.Join(s.journal.dir, traces[0].Start.UTC().Format(traceFile)))
			if err != nil || strings.Contains(string(raw), "secret-message") || strings.Contains(string(raw), "你好") || strings.Contains(string(raw), "hidden") || strings.Contains(string(raw), id) {
				t.Fatal("trace leaked content")
			}
		})
	}
}

func TestStreamFailures(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		fail       error
		want       int
	}{
		{"interrupted", `{"message":{"role":"assistant","content":"partial"},"done":false}`, nil, 502},
		{"model", `{"error":"sensitive"}`, nil, 502},
		{"wrong-role", `{"message":{"role":"user","content":"sensitive"},"done":true}`, nil, 502},
		{"too-large", `{"message":{"role":"assistant","content":"` + strings.Repeat("x", 32769) + `"},"done":true}`, nil, 502},
		{"store", `{"message":{"role":"assistant","content":"answer"},"done":true}`, errors.New("sensitive"), 503},
		{"conflict", `{"message":{"role":"assistant","content":"answer"},"done":true}`, errConflict, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, tc.body) }))
			defer model.Close()
			db := &fakeStore{fail: tc.fail}
			s := testServer(t, db, model.URL)
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, streamRequest(testOrigin, signIn(s, 1001), `{"message":"question"}`))
			tid := w.Header().Get("X-Trace-Id")
			traces, err := recent(s.journal.dir, tid)
			body := w.Body.String()
			if err != nil || len(traces) != 1 || traces[0].Status != tc.want || db.committed != 0 || w.Code != 200 || !strings.Contains(body, "event: error\n") || !strings.Contains(body, fmt.Sprintf(`"status":%d`, tc.want)) || strings.Contains(body, "event: done") || strings.Contains(body, "sensitive") {
				t.Fatalf("unexpected terminal result: %d %v", w.Code, traces)
			}
		})
	}
}

func TestStreamPreflight(t *testing.T) {
	s := testServer(t, &fakeStore{}, "")
	api := s.routes()
	token := signIn(s, 1002)
	for _, tc := range []struct {
		token, body string
		status      int
	}{
		{"", `{}`, 401},
		{token, `{"message":"hi","owner_id":123}`, 400},
		{token, `{"message":"hi","conversation_id":"` + randomID() + `"}`, 404},
	} {
		w := httptest.NewRecorder()
		api.ServeHTTP(w, streamRequest(testOrigin, tc.token, tc.body))
		if w.Code != tc.status || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") || strings.Contains(w.Body.String(), "event:") {
			t.Fatal(w.Code, w.Body)
		}
	}
	if wantsStream("*/*") || wantsStream("text/event-stream;q=0") || !wantsStream("application/json, text/event-stream; q=1") {
		t.Fatal("content negotiation")
	}
}

type brokenStream struct{ *httptest.ResponseRecorder }

func (brokenStream) FlushError() error { return io.ErrClosedPipe }

func TestHeartbeatCancelsOnWriteFailure(t *testing.T) {
	w := httptest.NewRecorder()
	stream := &eventStream{w: brokenStream{w}}
	ctx, stop := stream.heartbeat(context.Background(), time.Millisecond)
	defer stop()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("broken connection not detected")
	}
	stop()
	if w.Body.String() != ": keep-alive\n\n" {
		t.Fatal(w.Body)
	}
}

func TestStreamLocalQwen(t *testing.T) {
	if os.Getenv("WEBCHAT_TEST_QWEN") != "1" {
		t.Skip("set WEBCHAT_TEST_QWEN=1 to exercise the local Ollama model")
	}
	db := savedTurn{saved: make(chan turn, 1)}
	s := testServer(t, db, "http://127.0.0.1:11434")
	s.model.model = "qwen3.6:35b"
	s.model.client = client(90 * time.Second)
	token := signIn(s, 1001)
	api := httptest.NewServer(s.routes())
	defer api.Close()
	start := time.Now()
	resp, err := client(95 * time.Second).Do(streamRequest(api.URL, token, `{"message":"Give the numbers from 1 to 10 in ascending order, separated by spaces. No other text."}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	events := bufio.NewScanner(resp.Body)
	var deltas int
	var first time.Duration
	var done bool
	for events.Scan() {
		switch events.Text() {
		case "event: delta":
			if deltas == 0 {
				first = time.Since(start)
			}
			deltas++
		case "event: done":
			done = true
		}
	}
	if err := events.Err(); err != nil || deltas == 0 || !done || len(db.saved) != 1 {
		t.Fatal("local generation incomplete", err, deltas, done)
	}
	t.Logf("Local Ollama → SSE: %d deltas, first at %s, done at %s", deltas, first.Round(time.Millisecond), time.Since(start).Round(time.Millisecond))
}

func readStatus(t *testing.T, reader *bufio.Reader, step int, stage, label string) {
	t.Helper()
	data := readEvent(t, reader, "status")
	if len(data) != 3 || data["step"] != float64(step) || data["stage"] != stage || data["label"] != label {
		t.Fatalf("unexpected progress at step %d: %v", step, data)
	}
}

type slowSearch struct {
	savedTurn
	started, release, cancelled chan struct{}
}

func (s *slowSearch) search(ctx context.Context, owner int64, query string) ([]searchHit, error) {
	close(s.started)
	select {
	case <-s.release:
		return []searchHit{{Title: "secret_title", Snippet: "secret_body"}}, nil
	case <-ctx.Done():
		close(s.cancelled)
		return nil, ctx.Err()
	}
}

func TestProgressBeforeToolRelease(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run(fmt.Sprintf("disconnect=%t", stop), func(t *testing.T) {
			db := &slowSearch{
				savedTurn: savedTurn{saved: make(chan turn, 1)},
				started:   make(chan struct{}), release: make(chan struct{}), cancelled: make(chan struct{}),
			}
			var rounds atomic.Int32
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				switch rounds.Add(1) {
				case 1:
					fmt.Fprint(w, `{"message":{"role":"assistant","thinking":"secret_thought","tool_calls":[
						{"type":"function","function":{"name":"conversation_search","arguments":{"query":"secret_query"}}},
						{"type":"function","function":{"name":"secret_unknown","arguments":{}}},
						{"type":"function","function":{"name":"memory_search","arguments":{}}}]},"done":true}`)
				case 2:
					if !strings.Contains(string(body), "secret_title") || !strings.Contains(string(body), "secret_body") ||
						!strings.Contains(string(body), "error: unknown tool") {
						t.Error("missing tool exchanges")
					}
					fmt.Fprint(w, `{"message":{"role":"assistant","content":"answer"},"done":true}`)
				default:
					t.Error("unexpected call")
				}
			}))
			defer model.Close()
			s := testServer(t, db, model.URL)
			s.tools = true
			api := httptest.NewServer(s.routes())
			defer api.Close()
			resp, err := client(4 * time.Second).Do(streamRequest(api.URL, signIn(s, 1001), `{"message":"secret_question"}`))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			select {
			case <-db.started:
			case <-time.After(2 * time.Second):
				t.Fatal("tool did not start")
			}
			// Only this client can release the tool. A buffered status will
			// time out here, before the server can produce any answer.
			reader := bufio.NewReader(resp.Body)
			readEvent(t, reader, "meta")
			readStatus(t, reader, 1, "received", "已收到，正在准备处理…")
			readStatus(t, reader, 2, "thinking", "正在思考")
			readStatus(t, reader, 3, "tool", "正在查找历史对话")
			if rounds.Load() != 1 || len(db.saved) != 0 {
				t.Fatal("reply completed while tool was blocked")
			}
			t.Log("received, thinking and tool were read while search was blocked")
			if stop {
				resp.Body.Close()
				select {
				case <-db.cancelled:
				case <-time.After(2 * time.Second):
					t.Fatal("disconnect did not cancel blocked tool")
				}
				api.Close()
				if rounds.Load() != 1 || len(db.saved) != 0 {
					t.Fatal("continued after disconnect")
				}
				return
			}
			close(db.release)
			readStatus(t, reader, 4, "tool", "正在回忆相关信息")
			readStatus(t, reader, 5, "thinking", "正在思考")
			readStatus(t, reader, 6, "answering", "正在生成回答")
			if readEvent(t, reader, "delta")["text"] != "answer" || readEvent(t, reader, "done")["revision"] != float64(1) ||
				rounds.Load() != 2 || len(db.saved) != 1 {
				t.Fatal("wrong final answer or commit")
			}
			t.Log("after release: tool, thinking, answering, delta, done")
		})
	}
}

func TestProgressLabels(t *testing.T) {
	for name, want := range map[string]string{
		"gmail_search": "正在搜索邮件", "gmail_read": "正在读取邮件内容", "gmail_digest": "正在汇总邮件",
		"schedule_list": "正在查看定时任务", "schedule_create": "正在创建定时任务",
		"memory_recall": "正在回忆相关信息", "memory_search": "正在回忆相关信息",
		"conversation_search": "正在查找历史对话", "device_activity": "正在读取本机信息",
		"device_events": "正在读取本机信息", "device_reminders": "正在读取本机信息",
		"gmail_send": "正在处理相关数据", "secret_tool\nevent: done": "正在处理相关数据",
	} {
		if got := toolProgressLabel(name); got != want {
			t.Fatalf("unexpected label %q", got)
		}
	}
}

func TestProgressIsOptionalAndStopsAfterAnswer(t *testing.T) {
	var steps []chatStatus
	p := &streamProgress{send: func(name string, data any) error {
		steps = append(steps, data.(chatStatus))
		return errors.New("secret_error")
	}}
	p.report("received", "")
	p.report("secret_stage", "secret_tool")
	p.report("tool", "secret_tool")
	p.report("answering", "")
	p.report("answering", "")
	p.report("thinking", "")
	if len(steps) != 3 || steps[1] != (chatStatus{"tool", "正在处理相关数据", 2}) || steps[2].Step != 3 {
		t.Fatal(steps)
	}
}

type dropProgress struct {
	*httptest.ResponseRecorder
	statusErr error
}

func (w dropProgress) WriteString(frame string) (int, error) {
	if strings.HasPrefix(frame, "event: status\n") {
		return 0, w.statusErr
	}
	return w.ResponseRecorder.WriteString(frame)
}

func TestProgressFailureDoesNotLoseAnswer(t *testing.T) {
	var calls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"answer"},"done":true}`)
	}))
	defer model.Close()
	db := savedTurn{saved: make(chan turn, 1)}
	s := testServer(t, db, model.URL)
	token := signIn(s, 1001)
	write := func(err error) *bufio.Reader {
		w := dropProgress{httptest.NewRecorder(), err}
		s.routes().ServeHTTP(w, streamRequest(testOrigin, token, `{"message":"hello"}`))
		reader := bufio.NewReader(w.Body)
		readEvent(t, reader, "meta")
		return reader
	}
	reader := write(errors.New("optional event unsupported"))
	if readEvent(t, reader, "delta")["text"] != "answer" || readEvent(t, reader, "done")["revision"] != float64(1) ||
		calls.Load() != 1 || len(db.saved) != 1 {
		t.Fatal("failed to complete without progress")
	}
	<-db.saved
	reader = write(io.ErrClosedPipe)
	if readEvent(t, reader, "error")["status"] != float64(504) || calls.Load() != 1 || len(db.saved) != 0 {
		t.Fatal("ignored a disconnected client")
	}
}

func TestProgressFastFallbackAndAdmission(t *testing.T) {
	var calls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(404)
			return
		}
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":" "},"done":false}`)
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"ok"},"done":true}`)
	}))
	defer model.Close()
	s := testServer(t, &fakeStore{}, model.URL)
	s.fast = "fast"
	token := signIn(s, 1001)
	request := func() *bufio.Reader {
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, streamRequest(testOrigin, token, `{"message":"hi"}`))
		reader := bufio.NewReader(w.Body)
		readEvent(t, reader, "meta")
		readStatus(t, reader, 1, "received", "已收到，正在准备处理…")
		return reader
	}
	reader := request()
	readStatus(t, reader, 2, "thinking", "正在思考")
	readStatus(t, reader, 3, "thinking", "正在思考")
	readStatus(t, reader, 4, "answering", "正在生成回答")
	if readEvent(t, reader, "delta")["text"] != " " || readEvent(t, reader, "delta")["text"] != "ok" {
		t.Fatal("changed delta content")
	}
	readEvent(t, reader, "done")
	s.dailyLimit = 1
	if readEvent(t, request(), "error")["status"] != float64(429) || calls.Load() != 2 {
		t.Fatal("reported or attempted a blocked round")
	}
}
