package webchat

import (
	"encoding/json"
	"fmt"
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

func TestTraceOwnerAttribution(t *testing.T) {
	db := &fakeStore{}
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"ok"},"done":true}`)
	}))
	defer model.Close()
	s := testServer(t, db, model.URL)
	s.operatorID = 1001
	h := s.routes()
	a, b := signIn(s, 1001), signIn(s, 1002)
	chat := func(token string) {
		t.Helper()
		w := request(h, "POST", "/v1/chat", `{"message":"hi"}`, token)
		if w.Code != 200 {
			t.Fatalf("chat %d", w.Code)
		}
	}
	chat(a)
	chat(b)
	chat(b)

	// Non-operator cannot list owners or filter traces.
	if request(h, "GET", "/v1/traces/owners", "", b).Code != 403 {
		t.Fatal("owners leaked to non-operator")
	}
	if request(h, "GET", "/v1/traces?owner=1002", "", b).Code != 403 {
		t.Fatal("owner filter leaked to non-operator")
	}
	if request(h, "GET", "/v1/traces?owner=abc", "", a).Code != 400 {
		t.Fatal("bad owner filter accepted")
	}

	rows, err := recent(s.journal.dir, "")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int64]int{}
	for _, row := range rows {
		seen[row.Owner]++
	}
	if seen[1001] != 1 || seen[1002] != 2 {
		t.Fatalf("owner attribution wrong: %v", seen)
	}

	filtered := request(h, "GET", "/v1/traces?owner=1002", "", a)
	if filtered.Code != 200 {
		t.Fatalf("filter %d", filtered.Code)
	}
	var list []trace
	if json.Unmarshal(filtered.Body.Bytes(), &list) != nil || len(list) != 2 {
		t.Fatalf("filter returned %d rows", len(list))
	}
	for _, row := range list {
		if row.Owner != 1002 {
			t.Fatal("filter leaked another owner")
		}
	}

	// Owners endpoint reports per-account trace counts; pre-seed the login
	// cache so no GitHub call leaves the test process.
	s.logins = map[int64]string{1001: "admin-login", 1002: ""}
	owners := request(h, "GET", "/v1/traces/owners", "", a)
	if owners.Code != 200 {
		t.Fatalf("owners %d", owners.Code)
	}
	var got []traceOwner
	if json.Unmarshal(owners.Body.Bytes(), &got) != nil || len(got) != 2 {
		t.Fatalf("owners body %s", owners.Body)
	}
	if got[0].ID != 1001 || got[0].Login != "admin-login" || got[0].Traces != 1 ||
		got[1].ID != 1002 || got[1].Traces != 2 {
		t.Fatalf("owners %+v", got)
	}
}

func TestSocialIDsNeverUseGitHubDirectory(t *testing.T) {
	// An entry in the GitHub lookup cache must not be visible for social users.
	s := &server{logins: map[int64]string{socialOwnerBase: "wrong-provider", 15: "legacy"}}
	if got := s.loginFor(t.Context(), socialOwnerBase); got != "" {
		t.Fatal("social identity attributed to GitHub")
	}
	if got := s.loginFor(t.Context(), 15); got != "legacy" {
		t.Fatal("GitHub attribution changed")
	}
}
