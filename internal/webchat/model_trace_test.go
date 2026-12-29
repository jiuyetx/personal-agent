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
