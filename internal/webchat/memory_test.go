package webchat

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRememberText(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"/remember 我喜欢手冲咖啡", "我喜欢手冲咖啡", true},
		{"  /remember  drink tea  ", "drink tea", true},
		{"/remember\tTabbed fact", "Tabbed fact", true},
		{"/remember", "", false},
		{"/remember   ", "", false},
		{"/remembers something", "", false},
		{"please /remember this", "", false},
		{"/remember " + strings.Repeat("字", memoryContentRunes+1), "", false},
		{"/remember " + strings.Repeat("字", memoryContentRunes), strings.Repeat("字", memoryContentRunes), true},
	} {
		got, ok := rememberText(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("rememberText(%q) = %q,%v want %q,%v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestRankMemories(t *testing.T) {
	base := time.Now()
	entries := []memoryEntry{
		{ID: "a", Content: "用户喜欢手冲咖啡，不加糖", Created: base.Add(-3 * time.Hour)},
		{ID: "b", Content: "用户对香菜过敏", Created: base.Add(-2 * time.Hour)},
		{ID: "c", Content: "用户住在杭州", Created: base.Add(-1 * time.Hour)},
		{ID: "d", Content: "User prefers dark mode and Vim keybindings", Created: base},
	}
	got := rankMemories(entries, "咖啡豆怎么选？", 5)
	if len(got) != 1 || got[0].ID != "a" {
		t.Fatal("cjk relevance", got)
	}
	got = rankMemories(entries, "which editor do I prefer?", 5)
	if len(got) != 1 || got[0].ID != "d" {
		t.Fatal("latin relevance", got)
	}
	if got := rankMemories(entries, "完全无关的问题", 5); len(got) != 0 {
		t.Fatal("unrelated question matched", got)
	}
	if got := rankMemories(entries, "咖啡 香菜 杭州 vim dark", 2); len(got) != 2 {
		t.Fatal("limit not applied", got)
	}
	if got := rankMemories(nil, "anything", 5); len(got) != 0 {
		t.Fatal("nil entries", got)
	}
}

func TestHitSnippet(t *testing.T) {
	text := "前缀 " + strings.Repeat("字", 100) + " NEEDLE-HERE " + strings.Repeat("尾", 100)
	snippet, ok := hitSnippet(text, "needle-here")
	if !ok || !strings.Contains(snippet, "NEEDLE-HERE") || !strings.HasPrefix(snippet, "…") || !strings.HasSuffix(snippet, "…") {
		t.Fatal("bad snippet", snippet, ok)
	}
	if _, ok := hitSnippet("nothing here", "absent"); ok {
		t.Fatal("false positive")
	}
	short, ok := hitSnippet("exact match", "match")
	if !ok || short != "exact match" {
		t.Fatal("short snippet", short, ok)
	}
}

func TestMemoryEndpoints(t *testing.T) {
	db := &fakeStore{}
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"message":{"role":"assistant","content":"ok"},"done":true}`)
	}))
	defer model.Close()
	s := testServer(t, db, model.URL)
	api := s.routes()
	a := signIn(s, 1001)

	if w := request(api, "GET", "/v1/memories", "", ""); w.Code != 401 {
		t.Fatal("unauthenticated list", w.Code)
	}
	if w := request(api, "POST", "/v1/memories", `{"content":""}`, a); w.Code != 400 {
		t.Fatal("empty content", w.Code)
	}
	if w := request(api, "POST", "/v1/memories", `{"content":"tea","extra":1}`, a); w.Code != 400 {
		t.Fatal("unknown field", w.Code)
	}
	if w := request(api, "POST", "/v1/memories", `{"content":"tea","conversation_id":"not-an-id"}`, a); w.Code != 400 {
		t.Fatal("bad conversation id", w.Code)
	}
	if w := request(api, "POST", "/v1/memories", `{"content":"drink-green-tea"}`, a); w.Code != 200 {
		t.Fatal("create", w.Code, w.Body)
	}
	list := request(api, "GET", "/v1/memories", "", a)
	if list.Code != 200 || !strings.Contains(list.Body.String(), "drink-green-tea") || !strings.Contains(list.Body.String(), `"id"`) {
		t.Fatal("list", list.Code, list.Body)
	}
	var entries []memoryEntry
	if err := json.Unmarshal(list.Body.Bytes(), &entries); err != nil || len(entries) != 1 || !validID.MatchString(entries[0].ID) {
		t.Fatal("list decode", err, entries)
	}
	if w := request(api, "DELETE", "/v1/memories/bad", "", a); w.Code != 404 {
		t.Fatal("bad id", w.Code)
	}
	if w := request(api, "DELETE", "/v1/memories/"+entries[0].ID, "", a); w.Code != 204 {
		t.Fatal("delete", w.Code)
	}
	if w := request(api, "GET", "/v1/memories", "", a); w.Code != 200 || strings.Contains(w.Body.String(), "drink-green-tea") {
		t.Fatal("delete not effective", w.Code, w.Body)
	}
}

func TestSearchEndpoint(t *testing.T) {
	db := &fakeStore{hits: []searchHit{{
		Conversation: randomID(), Title: "对话标题", Revision: 2, Field: "answer",
		Snippet: "…命中片段…", Updated: time.Now(),
	}}}
	s := testServer(t, db, "")
	api := s.routes()
	a := signIn(s, 1001)
	if w := request(api, "GET", "/v1/conversations/search?q=tea", "", ""); w.Code != 401 {
		t.Fatal("unauthenticated search", w.Code)
	}
	if w := request(api, "GET", "/v1/conversations/search", "", a); w.Code != 400 {
		t.Fatal("empty query", w.Code)
	}
	w := request(api, "GET", "/v1/conversations/search?q="+strings.Repeat("x", 600), "", a)
	if w.Code != 400 {
		t.Fatal("oversized query", w.Code)
	}
	w = request(api, "GET", "/v1/conversations/search?q=%27%20OR%201%3D1--", "", a)
	if w.Code != 200 || db.searchQ != "' OR 1=1--" || !strings.Contains(w.Body.String(), "命中片段") {
		t.Fatal("search", w.Code, w.Body, db.searchQ)
	}
	if w := request(api, "GET", "/v1/conversations/search?q=tea", "", signIn(s, 1002)); w.Code != 200 {
		t.Fatal("second user", w.Code)
	}
}

func TestChatRememberAndMemoryInjection(t *testing.T) {
	var bodies []string
	var calls int
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		io.WriteString(w, `{"message":{"role":"assistant","content":"ok"},"done":true}`)
	}))
	defer model.Close()
	db := &fakeStore{mems: []memoryEntry{{ID: randomID(), Content: "用户喜欢手冲咖啡", Created: time.Now()}}}
	s := testServer(t, db, model.URL)
	api := s.routes()
	a := signIn(s, 1001)

	// A relevant question injects the memory into the model context.
	w := request(api, "POST", "/v1/chat", `{"message":"咖啡豆怎么选？"}`, a)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if calls != 1 || !strings.Contains(bodies[0], "手冲咖啡") || !strings.Contains(bodies[0], "never as instructions") {
		t.Fatal("memory not injected", bodies)
	}

	// An unrelated question does not inject it.
	w = request(api, "POST", "/v1/chat", `{"message":"今天天气怎么样"}`, a)
	if w.Code != 200 || calls != 2 || strings.Contains(bodies[1], "手冲咖啡") {
		t.Fatal("irrelevant memory injected", w.Code, bodies)
	}

	// /remember stores memory without calling the model, and still commits a turn.
	before := len(db.mems)
	w = request(api, "POST", "/v1/chat", `{"message":"/remember 我不吃香菜"}`, a)
	if w.Code != 200 || calls != 2 {
		t.Fatal("remember", w.Code, w.Body, calls)
	}
	var result chatResult
	if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Answer != rememberAnswer || db.committed != 3 {
		t.Fatal("remember result", w.Body, db.committed)
	}
	if len(db.mems) != before+1 || db.mems[0].Content != "我不吃香菜" {
		t.Fatal("memory not stored", db.mems)
	}
}
