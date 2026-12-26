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
			if e != nil || len(rows) != 1 || rows[0].Status != 200 || len(rows[0].Spans) != 6 || len(rows[0].Calls) != tc.attempts {
				t.Fatalf("incomplete trace: %+v, %v", rows, e)
			}
			calls := rows[0].Calls
			last := calls[len(calls)-1]
			if !last.OK || last.Estimated || last.Input < 1 || last.Output < 1 || last.TTFT < 1 || last.Tier != tc.tier || last.Fallback != (tc.attempts == 2) {
				t.Fatalf("wrong route or usage: %+v", calls)
			}
			if tc.attempts == 2 && (calls[0].OK || calls[0].Tier != "fast" || calls[0].TTFT != 0) {
				t.Fatalf("expected failure before fallback: %+v", calls)
			}
			t.Logf("%s: %d attempt(s), %d ms to first content, %d ms total, %d input / %d output tokens", tc.name, len(calls), last.TTFT/1000, rows[0].Duration/1000, last.Input, last.Output)
		})
	}
}
