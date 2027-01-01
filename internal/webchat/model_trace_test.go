package webchat

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/modeltrace"
)

func TestChatRecordsModelHops(t *testing.T) {
	const delta = `{"message":{"role":"assistant","content":"ok"},"done":false}`
	const done = `{"message":{"role":"assistant","content":""},"done":true,"prompt_eval_count":3,"eval_count":2}`
	for _, tc := range []struct {
		name, relay, ollama, stream, link string
		httpStatus, traceStatus           int
	}{
		{"success", "ok,12,0", "ok,300,200", delta + "\n" + done, "ok", 200, 200},
		{"rejected", "tool_schema,10,400", "", "", "ok", 400, 502},
		{"Ollama timeout", "ok,11,0", "timeout,40,0", "", "ok", 502, 502},
		{"failure after delta", "ok,14,0", "inference_error,400,200", delta, "ok", 200, 502},
		{"lost trailer", "ok,14,0", "", delta, "result_missing", 200, 502},
		{"legacy relay", "", "", delta + "\n" + done, "", 200, 200},
		{"unknown diagnostics", "private,14,0", "private,500,200", delta, "", 200, 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.relay != "" {
					w.Header().Set(modeltrace.RelayHeader, tc.relay)
				}
				w.Header().Add("Trailer", modeltrace.OllamaTrailer)
				w.WriteHeader(tc.httpStatus)
				if tc.stream != "" {
					fmt.Fprintln(w, tc.stream)
				}
				if tc.ollama != "" {
					w.Header().Set(modeltrace.OllamaTrailer, tc.ollama)
				}
			}))
			defer relay.Close()
			s := testServer(t, savedTurn{saved: make(chan turn, 1)}, relay.URL)
			w := httptest.NewRecorder()
			r := streamRequest(testOrigin, signIn(s, 1001), `{"message":"private-question"}`)
			s.routes().ServeHTTP(w, r)
			rows, err := recent(s.journal.dir, w.Header().Get("X-Trace-Id"))
			if err != nil || len(rows) != 1 || rows[0].Status != tc.traceStatus || len(rows[0].Calls) != 1 {
				t.Fatalf("unexpected trace: %+v, %v", rows, err)
			}
			call := rows[0].Calls[0]
			if call.OK != (tc.traceStatus == 200) {
				t.Fatalf("unexpected result: %+v", call)
			}
			if tc.link == "" {
				if call.Path != nil {
					t.Fatalf("unrecognized relay returned diagnostics: %+v", call.Path)
				}
			} else {
				p := call.Path
				wantRelay, _ := modeltrace.Decode(tc.relay, modeltrace.RelayHeader)
				wantOllama, hasOllama := modeltrace.Decode(tc.ollama, modeltrace.OllamaTrailer)
				if p == nil || p.Link == nil || p.Link.Code != tc.link || p.Relay == nil || *p.Relay != wantRelay ||
					hasOllama != (p.Ollama != nil) || hasOllama && *p.Ollama != wantOllama {
					t.Fatalf("unexpected path: %+v", p)
				}
			}
			raw, err := json.Marshal(rows)
			if err != nil || strings.Contains(string(raw), "private") || strings.Contains(w.Body.String(), "X-Pa-") {
				t.Fatal("private diagnostic details escaped")
			}
		})
	}
}

func TestTraceRelayConnectionRefused(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()
	s := testServer(t, savedTurn{saved: make(chan turn, 1)}, "http://"+addr)
	s.model.client = client(2 * time.Second)
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, streamRequest(testOrigin, signIn(s, 1001), `{"message":"test"}`))
	rows, err := recent(s.journal.dir, w.Header().Get("X-Trace-Id"))
	if err != nil || len(rows) != 1 || rows[0].Status != 502 || len(rows[0].Calls) != 1 {
		t.Fatalf("unexpected trace: %+v, %v", rows, err)
	}
	p := rows[0].Calls[0].Path
	if p == nil || p.Link == nil || p.Link.Code != "connection_refused" || p.Relay != nil || p.Ollama != nil {
		t.Fatalf("failure incorrectly attributed: %+v", p)
	}
}

func TestOllamaBreakdownTimingsPassthroughAndLegacyCompat(t *testing.T) {
	t.Run("streaming breakdown timings", func(t *testing.T) {
		relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintln(w, `{"message":{"role":"assistant","content":"hi"},"done":false}`)
			fmt.Fprintln(w, `{"message":{"role":"assistant","content":""},"done":true,"prompt_eval_count":120,"eval_count":50,"load_duration":150000000,"prompt_eval_duration":420000000,"eval_duration":1000000000}`)
		}))
		defer relay.Close()
		s := testServer(t, savedTurn{saved: make(chan turn, 1)}, relay.URL)
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, streamRequest(testOrigin, signIn(s, 1001), `{"message":"hello"}`))
		rows, err := recent(s.journal.dir, w.Header().Get("X-Trace-Id"))
		if err != nil || len(rows) != 1 || len(rows[0].Calls) != 1 {
			t.Fatalf("unexpected trace: %+v %v", rows, err)
		}
		c := rows[0].Calls[0]
		if c.LoadUS != 150000 || c.PromptEvalUS != 420000 || c.EvalUS != 1000000 || c.Output != 50 || c.Estimated {
			t.Fatalf("unexpected breakdown call: %+v", c)
		}
	})

	t.Run("non-streaming and legacy relay without fields", func(t *testing.T) {
		relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintln(w, `{"message":{"role":"assistant","content":"ok"},"done":true,"prompt_eval_count":10,"eval_count":5}`)
		}))
		defer relay.Close()
		s := testServer(t, &fakeStore{}, relay.URL)
		w := request(s.routes(), "POST", "/v1/chat", `{"message":"hello"}`, signIn(s, 1001))
		if w.Code != 200 {
			t.Fatalf("status=%d", w.Code)
		}
		rows, err := recent(s.journal.dir, w.Header().Get("X-Trace-Id"))
		if err != nil || len(rows) != 1 || len(rows[0].Calls) != 1 {
			t.Fatalf("unexpected trace: %+v %v", rows, err)
		}
		c := rows[0].Calls[0]
		if c.LoadUS != 0 || c.PromptEvalUS != 0 || c.EvalUS != 0 {
			t.Fatalf("legacy relay should leave breakdown zero: %+v", c)
		}
		raw, _ := json.Marshal(c)
		for _, k := range []string{"load_us", "prompt_eval_us", "eval_us"} {
			if strings.Contains(string(raw), k) {
				t.Fatalf("zero breakdown field %s must be omitted from JSONL: %s", k, raw)
			}
		}
	})

	t.Run("completeTools breakdown timings", func(t *testing.T) {
		var round int
		relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			round++
			if round == 1 {
				fmt.Fprintln(w, `{"message":{"role":"assistant","content":"","tool_calls":[{"type":"function","function":{"name":"memory_search","arguments":{"query":"go"}}}]},"done":true,"prompt_eval_count":90,"eval_count":20,"load_duration":80000000,"prompt_eval_duration":210000000,"eval_duration":400000000}`)
				return
			}
			fmt.Fprintln(w, `{"message":{"role":"assistant","content":"已找到相关记录"},"done":true,"prompt_eval_count":140,"eval_count":35,"load_duration":5000000,"prompt_eval_duration":180000000,"eval_duration":700000000}`)
		}))
		defer relay.Close()
		s := testServer(t, &fakeStore{}, relay.URL)
		s.tools = true
		tr := &trace{ID: randomID(), Start: time.Now()}
		ans, err := s.infer(t.Context(), tr, 1001, nil, nil, "帮我查一下记忆里的 Go 笔记", randomID(), nil, nil, false)
		if err != nil || ans != "已找到相关记录" {
			t.Fatalf("unexpected infer result: %q %v", ans, err)
		}
		if len(tr.Calls) != 2 {
			t.Fatalf("expected 2 completeTools calls, got %d: %+v", len(tr.Calls), tr.Calls)
		}
		if tr.Calls[0].LoadUS != 80000 || tr.Calls[0].PromptEvalUS != 210000 || tr.Calls[0].EvalUS != 400000 || tr.Calls[0].Output != 20 {
			t.Fatalf("unexpected round 1 completeTools breakdown: %+v", tr.Calls[0])
		}
		if tr.Calls[1].LoadUS != 5000 || tr.Calls[1].PromptEvalUS != 180000 || tr.Calls[1].EvalUS != 700000 || tr.Calls[1].Output != 35 {
			t.Fatalf("unexpected round 2 completeTools breakdown: %+v", tr.Calls[1])
		}
	})
}
