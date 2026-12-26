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
