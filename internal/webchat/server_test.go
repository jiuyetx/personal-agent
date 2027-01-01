package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testOrigin = "https://chat.example.test"

type fakeSessions struct {
	mu     sync.Mutex
	owners map[string]int64
}

func (f *fakeSessions) replaceSession(_ context.Context, previous, digest string, owner int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.owners, previous)
	f.owners[digest] = owner
	return nil
}

func (f *fakeSessions) sessionOwner(_ context.Context, digest string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if owner := f.owners[digest]; owner != 0 {
		return owner, nil
	}
	return 0, errUnauthenticated
}

func (f *fakeSessions) revokeSession(_ context.Context, digest string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.owners, digest)
	return nil
}

func testServer(t *testing.T, db storage, endpoint string) *server {
	t.Helper()
	j, err := openJournal(filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	authn, err := newAuth(Config{Origin: testOrigin, ClientID: "test-client", ClientSecret: "secret", Key: make([]byte, 32)},
		&fakeSessions{owners: make(map[string]int64)})
	if err != nil {
		t.Fatal(err)
	}
	s := &server{auth: authn, store: db,
		model: ollama{client(3 * time.Second), "synthetic", endpoint}, journal: j, active: map[int64]bool{}}
	t.Cleanup(s.shutdownBG)
	return s
}

func signIn(s *server, owner int64) string {
	return s.auth.issue(httptest.NewRecorder(), httptest.NewRequest("GET", testOrigin+callback, nil), owner)
}

func request(h http.Handler, method, path, body, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, testOrigin+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("X-User-Id", "1001")
	req.Header.Set("Authorization", "Bearer fake-token")
	req.Header.Set("X-Trace-Id", "unsafe-trace-value")
	if token != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGitHubIdentity(t *testing.T) {
	s := testServer(t, nil, "")
	api := s.routes()
	start := request(api, "GET", "/auth/github", "", "")
	redirect, err := url.Parse(start.Header().Get("Location"))
	if err != nil || redirect.Host != "github.com" || redirect.Query().Get("scope") != "" {
		t.Fatal("bad authorization URL")
	}
	login := start.Result().Cookies()[0]
	state, verifier, _ := strings.Cut(login.Value, ".")
	if !login.HttpOnly || !login.Secure || redirect.Query().Get("state") != state || redirect.Query().Get("code_challenge_method") != "S256" {
		t.Fatal("login state missing")
	}
	calls := 0
	s.auth.client = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		calls++
		body := ""
		switch r.URL.String() {
		case "https://github.com/login/oauth/access_token":
			if r.FormValue("code") != "short-code" || r.FormValue("code_verifier") != verifier {
				t.Fatal("bad PKCE exchange")
			}
			body = `{"access_token":"private-github-token"}`
		case "https://api.github.com/user":
			if r.Header.Get("Authorization") != "Bearer private-github-token" {
				t.Fatal("missing github bearer")
			}
			body = `{"id":987654,"login":"mutable"}`
		default:
			t.Fatal("unexpected endpoint")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	finish := func(v string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", testOrigin+callback+"?code=short-code&state="+v, nil)
		r.AddCookie(login)
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		return w
	}
	if finish("bad").Code != 403 || calls != 0 {
		t.Fatal("accepted invalid state")
	}
	w := finish(state)
	if w.Code != 303 || calls != 2 || w.Header().Get("Location") != testOrigin+"/" {
		t.Fatal("callback", w.Code)
	}
	var token string
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookie && c.Secure && c.HttpOnly && c.SameSite == http.SameSiteLaxMode {
			token = c.Value
		}
	}
	owner, err := s.auth.sessions.sessionOwner(t.Context(), s.auth.digest(token))
	if token == "" || err != nil || owner != 987654 || strings.Contains(fmt.Sprint(w.Header()), "private-github-token") {
		t.Fatal("wrong identity or token exposure")
	}
	r := httptest.NewRequest("POST", testOrigin+"/v1/chat", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	r.Header.Set("Origin", "https://other.example.test")
	bad := httptest.NewRecorder()
	api.ServeHTTP(bad, r)
	if bad.Code != 403 {
		t.Fatal("cross-origin write")
	}
	if request(api, "POST", "/auth/logout", "", token).Code != 204 || request(api, "POST", "/v1/chat", "{}", token).Code != 401 {
		t.Fatal("session not revoked")
	}
}

type fakeStore struct {
	storage
	committed int
	fail      error
	mems      []memoryEntry
	memErr    error
	hits      []searchHit
	searchQ   string
}

func (f *fakeStore) history(_ context.Context, owner int64, id string, before int64) ([]turn, error) {
	if owner != 1001 {
		return nil, errMissing
	}
	return []turn{{Revision: 1, Question: "first-private", Answer: "reply-private"}}, nil
}
func (f *fakeStore) appendTurn(_ context.Context, owner int64, id string, v turn) error {
	if f.fail != nil {
		return f.fail
	}
	f.committed++
	return nil
}
func (f *fakeStore) memories(context.Context, int64) ([]memoryEntry, error) {
	return f.mems, f.memErr
}
func (f *fakeStore) addMemory(_ context.Context, owner int64, content, conversation string) (memoryEntry, error) {
	if f.memErr != nil {
		return memoryEntry{}, f.memErr
	}
	e := memoryEntry{ID: randomID(), Content: content, Conversation: conversation, Created: time.Now(), Updated: time.Now()}
	f.mems = append([]memoryEntry{e}, f.mems...)
	return e, nil
}
func (f *fakeStore) removeMemory(_ context.Context, owner int64, id string) error {
	for i, m := range f.mems {
		if m.ID == id {
			f.mems = append(f.mems[:i], f.mems[i+1:]...)
			return nil
		}
	}
	return errMissing
}
func (f *fakeStore) search(_ context.Context, owner int64, query string) ([]searchHit, error) {
	f.searchQ = query
	return f.hits, nil
}

func TestChatIsolationAndTraces(t *testing.T) {
	db := &fakeStore{}
	calls := make(chan string, 4)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("unexpected model request")
		}
		raw, _ := io.ReadAll(r.Body)
		calls <- string(raw)
		if strings.Contains(string(raw), "model-fail") {
			http.Error(w, "private-upstream-error", 500)
			return
		}
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"private-response"},"done":true}`)
	}))
	defer model.Close()
	s := testServer(t, db, model.URL)
	api := s.routes()
	a, b := signIn(s, 1001), signIn(s, 1002)
	id := randomID()
	body := `{"message":"/archive private-message","conversation_id":"` + id + `"}`
	chat := func(token, input string, code int) string {
		t.Helper()
		w := request(api, "POST", "/v1/chat", input, token)
		tid := w.Header().Get("X-Trace-Id")
		if w.Code != code || !validID.MatchString(tid) || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("status %d expected %d", w.Code, code)
		}
		if code != 200 && strings.Contains(w.Body.String(), "private") {
			t.Fatal("leaking error")
		}
		traces, err := recent(s.journal.dir, tid)
		if err != nil || len(traces) != 1 || traces[0].Status != code || len(traces[0].Spans) == 0 {
			t.Fatalf("missing trace %v %v", traces, err)
		}
		return tid
	}
	chat("", body, 401)
	chat(b, body, 404)
	chat(a, `{"message":"hello","owner_id":1002}`, 400)
	chat(a, `{"message":"hello","tools":[]}`, 400)
	chat(a, `{"message":"hello"}{}`, 400)
	s.active[1001] = true
	chat(a, body, 429)
	delete(s.active, 1001)
	if len(calls) != 0 {
		t.Fatal("rejected request reached model")
	}
	tid := chat(a, body, 200)
	var input struct {
		Messages []message `json:"messages"`
	}
	raw := <-calls
	if json.Unmarshal([]byte(raw), &input) != nil || len(input.Messages) != 4 || input.Messages[1].Content != "first-private" || input.Messages[3].Content != "/archive private-message" || strings.Contains(raw, `"tools"`) {
		t.Fatal("unexpected model context")
	}
	chat(b, `{"message":"B-only"}`, 200)
	if raw := <-calls; strings.Contains(raw, "private") || !strings.Contains(raw, "B-only") {
		t.Fatal("leaked model context")
	}
	chat(a, `{"message":"model-fail"}`, 502)
	db.fail = errors.New("private-db-error")
	chat(a, body, 503)
	if db.committed != 2 {
		t.Fatal("unexpected writes")
	}
	logs, err := os.ReadFile(filepath.Join(s.journal.dir, time.Now().UTC().Format(traceFile)))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"private", "B-only", "fake-token", "unsafe-trace-value", id, a, b, "model-fail", "owner_id", "/archive"} {
		if strings.Contains(string(logs), secret) {
			t.Fatal("trace contained sensitive data")
		}
	}
	if request(api, "GET", "/?id="+tid, "", a).Code != 404 {
		t.Fatal("public trace route")
	}
	password := opaque()
	view, err := Viewer(s.journal.dir, password)
	if err != nil {
		t.Fatal(err)
	}
	if request(view, "GET", "/", "", a).Code != 401 {
		t.Fatal("chat session accepted as operator")
	}
	r := httptest.NewRequest("GET", "/?id="+tid, nil)
	r.SetBasicAuth("operator", password)
	w := httptest.NewRecorder()
	view.ServeHTTP(w, r)
	for _, v := range []string{tid, "session", "validate", "admission", "history", "ollama.chat", "commit", " ms", "</html>"} {
		if !strings.Contains(w.Body.String(), v) {
			t.Fatal("trace missing", v, w.Body)
		}
	}
	if strings.Contains(w.Body.String(), "ZgotmplZ") {
		t.Fatal("invalid timeline styles")
	}
}

func TestTraceRetentionAndInterruptedRequest(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "traces")
	if _, err := openJournal(dir); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, name := range []string{now.AddDate(0, 0, -7).Format(traceFile), now.AddDate(0, 0, -6).Format(traceFile), "2020-01-01.jsonl"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	j, err := openJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 2 || files[0].Name() != "2020-01-01.jsonl" || files[1].Name() != now.AddDate(0, 0, -6).Format(traceFile) {
		t.Fatal("retention", files, err)
	}
	pending := trace{ID: randomID(), Start: now}
	if err := j.record(&pending); err != nil {
		t.Fatal(err)
	}
	traces, err := recent(dir, pending.ID)
	if err != nil || len(traces) != 1 || traces[0].Status != 0 {
		t.Fatal("lost interrupted request", err)
	}
}

func TestConcurrentRequests(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), "wait-A") {
			close(started)
			<-release
		}
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"ok"},"done":true}`)
	}))
	defer model.Close()
	s := testServer(t, &fakeStore{}, model.URL)
	api := s.routes()
	a, b := signIn(s, 1001), signIn(s, 1002)
	done := make(chan int, 1)
	go func() { done <- request(api, "POST", "/v1/chat", `{"message":"wait-A"}`, a).Code }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("model not reached")
	}
	duplicate := request(api, "POST", "/v1/chat", `{"message":"more"}`, a)
	other := request(api, "POST", "/v1/chat", `{"message":"B"}`, b)
	close(release)
	if code := <-done; code != 200 || duplicate.Code != 429 || other.Code != 200 {
		t.Fatal(code, duplicate.Code, other.Code)
	}
}

func TestConversationTitle(t *testing.T) {
	for input, want := range map[string]string{
		"比较 Java 和 C#":                                "比较 Java 和 C#",
		"  ## Go\n\n  并发\t问题  ":                       "Go 并发 问题",
		"![湖景](https://example.org/secret.jpg)  介绍一下": "湖景 介绍一下",
		"```java\nclass Hello {}\n```":                "class Hello {}",
		"   ":                                         "未命名对话",
		strings.Repeat("字", 35) + "💡还有更多":             strings.Repeat("字", 35) + "💡…",
	} {
		if got := conversationTitle(input); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestStoreHandlerContract(t *testing.T) {
	db := &store{}
	s := testServer(t, db, "")
	token := signIn(s, 42)
	handler := s.withStore(time.Second, 4, func(ctx context.Context, st *store, owner int64, r *http.Request) (any, error) {
		if _, ok := ctx.Deadline(); !ok || st != db || owner != 42 {
			t.Fatal("missing handler deadline or wrong store/owner")
		}
		if !decodeBody(r, &struct{}{}) {
			return nil, errInvalid
		}
		if r.URL.Path == "/conflict" {
			return nil, conflictError{Conflicts: []string{"overlap"}}
		}
		return noContent{}, nil
	})
	for _, tc := range []struct {
		path, body, token string
		status            int
	}{
		{"/", "{}", "", 401},
		{"/", "{}{}", token, 400},
		{"/", "{}   ", token, 400},
		{"/", "{}", token, 204},
		{"/conflict", "{}", token, 409},
	} {
		got := request(handler, "POST", tc.path, tc.body, tc.token)
		if got.Code != tc.status || (tc.status == 204 && got.Body.Len() != 0) ||
			(tc.status == 409 && !strings.Contains(got.Body.String(), `"conflicts":["overlap"]`)) {
			t.Errorf("%s %q: expected %d, got %d %s", tc.path, tc.body, tc.status, got.Code, got.Body)
		}
	}
}
