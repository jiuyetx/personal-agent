package webchat

import (
	"fmt"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Point WEBCHAT_TEST_RELAY_PORT at a loopback webchat-model relay with both
// Qwen models enabled. Only the model is live. The user, session, store and
// journal are isolated, and the relay receives no authentication data.
func TestDualQwenRelayLive(t *testing.T) {
	port := os.Getenv("WEBCHAT_TEST_RELAY_PORT")
	if port == "" {
		t.Skip("requires local dual-model relay")
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		t.Fatal("invalid loopback port")
	}
	for _, tc := range []struct {
		name, fast, question, tier string
		attempts                   int
	}{
		{"short", "qwen3.5:4b", "只回复数字 17", "fast", 1},
		{"complex", "qwen3.5:4b", "分析 10+7，只回复数字。", "primary", 1},
		{"relay-denied", "pa-missing-model:local-test", "只回复数字 17", "primary", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := savedTurn{saved: make(chan turn, 2)}
			s := testServer(t, db, fmt.Sprintf("http://127.0.0.1:%d", n))
			s.model.model, s.fast = "qwen3.6:35b", tc.fast
			s.model.client = client(90 * time.Second)
			msg := fmt.Sprintf(`{"message":%q}`, tc.question)
			r := streamRequest(testOrigin, signIn(s, 1001), msg)
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, r)
			body := w.Body.String()
			if w.Code != 200 || !strings.Contains(body, "event: delta") || !strings.Contains(body, "event: done") || len(db.saved) != 1 || !strings.Contains((<-db.saved).Answer, "17") {
				t.Fatalf("unexpected stream or commit, status=%d", w.Code)
			}
			rows, e := recent(s.journal.dir, w.Header().Get("X-Trace-ID"))
			if e != nil || len(rows) != 1 || rows[0].Status != 200 || len(rows[0].Calls) != tc.attempts {
				t.Fatalf("incomplete trace: %+v, %v", rows, e)
			}
			spans := rows[0].Spans
			if len(spans) == 0 || spans[len(spans)-1].Stage != "commit" {
				t.Fatal("the reply was not committed")
			}
			calls := rows[0].Calls
			last := calls[len(calls)-1]
			if !last.OK || last.Estimated || last.Input < 1 || last.Output < 1 || last.TTFT < 1 || last.Tier != tc.tier || last.Fallback != (tc.attempts == 2) {
				t.Fatalf("wrong route or usage: %+v", calls)
			}
			if last.Path == nil || last.Path.Link == nil || last.Path.Link.Code != "ok" ||
				last.Path.Relay == nil || last.Path.Relay.Code != "ok" ||
				last.Path.Ollama == nil || last.Path.Ollama.Code != "ok" {
				t.Fatalf("expected successful results for every hop: %+v", last.Path)
			}
			if tc.attempts == 2 && (calls[0].OK || calls[0].Tier != "fast" || calls[0].TTFT != 0 ||
				calls[0].Path == nil || calls[0].Path.Relay == nil || calls[0].Path.Relay.Code != "model_denied" ||
				calls[0].Path.Ollama != nil) {
				t.Fatalf("expected failure before fallback: %+v", calls)
			}
			t.Logf("%s: %d attempt(s), %d ms to first content, %d ms total, %d input / %d output tokens", tc.name, len(calls), last.TTFT/1000, rows[0].Duration/1000, last.Input, last.Output)
		})
	}
}

// Run the same authenticated chat handler used by the app, with synthetic
// accounts and memory. This exercises both V3 request shapes and the save.
func TestPersonalizedRelayLive(t *testing.T) {
	port := os.Getenv("WEBCHAT_TEST_RELAY_PORT")
	if port == "" {
		t.Skip("requires local dual-model relay")
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		t.Fatal("invalid loopback port")
	}
	for _, tc := range []struct{ tier, question string }{
		{"fast", "只回复数字 17。"},
		{"primary", "分析 10+7，只回复结果数字，不调用工具。"},
	} {
		t.Run(tc.tier, func(t *testing.T) {
			db := &fakeStore{mems: []memoryEntry{{Kind: "preference", Content: "请简短回答。"}}}
			s := testServer(t, db, fmt.Sprintf("http://127.0.0.1:%d", n))
			s.model.model, s.fast, s.tools = "qwen3.6:35b", "qwen3.5:4b", true
			s.model.client = client(90 * time.Second)
			r := streamRequest(testOrigin, signIn(s, 1001), fmt.Sprintf(`{"message":%q}`, tc.question))
			r.Header.Set("X-Webchat-Device", "ios")
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, r)
			if w.Code != 200 || !strings.Contains(w.Body.String(), "event: delta") ||
				!strings.Contains(w.Body.String(), "event: done") || db.committed != 1 {
				t.Fatalf("chat stalled or was not saved: HTTP %d, saved %d", w.Code, db.committed)
			}
			rows, err := recent(s.journal.dir, w.Header().Get("X-Trace-ID"))
			if err != nil || len(rows) != 1 || len(rows[0].Calls) != 1 ||
				!rows[0].Calls[0].OK || rows[0].Calls[0].Tier != tc.tier {
				t.Fatalf("unexpected model routing: %+v, %v", rows, err)
			}
			path := rows[0].Calls[0].Path
			if path == nil || path.Ollama == nil || path.Ollama.Code != "ok" || path.Ollama.Status != 200 {
				t.Fatalf("missing completion diagnostics: %+v", path)
			}
		})
	}
}
