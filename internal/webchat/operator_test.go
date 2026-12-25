package webchat

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTraceOperatorAndAccountSwitch(t *testing.T) {
	s := testServer(t, nil, "")
	h := s.routes()
	a, b := signIn(s, 1001), signIn(s, 1002)
	if request(h, "GET", "/v1/traces", "", a).Code != 403 {
		t.Fatal("unset operator")
	}
	s.operatorID = 1001
	for token, want := range map[string]int{"": 401, a: 200, b: 403} {
		if got := request(h, "GET", "/v1/traces", "", token); got.Code != want {
			t.Fatal("trace access", got.Code)
		}
	}
	info := request(h, "GET", "/v1/session", "", a)
	var data struct {
		ID       string `json:"session_id"`
		Operator bool   `json:"operator"`
	}
	if json.Unmarshal(info.Body.Bytes(), &data) != nil || !data.Operator || !validID.MatchString(data.ID) || strings.Contains(info.Body.String(), a) {
		t.Fatal("session")
	}
	r := httptest.NewRequest("POST", "/v1/chat", strings.NewReader(`{"message":"old draft"}`))
	r.Header.Set("Origin", testOrigin)
	r.Header.Set("X-Webchat-Session", data.ID)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: b})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal("stale tab", w.Code)
	}
	traceID := w.Header().Get("X-Trace-Id")
	view := request(h, "GET", "/v1/traces?id="+traceID, "", a)
	if view.Code != 200 || !strings.Contains(view.Body.String(), traceID) || strings.Contains(view.Body.String(), "old draft") {
		t.Fatal("trace not isolated")
	}
	if request(h, "GET", "/v1/traces?id="+traceID, "", b).Code != 403 {
		t.Fatal("id did not enforce operator")
	}
}
