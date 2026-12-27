package webchat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/chat"
)

// scopedStore keys memories, hits and added entries by owner so tests can
// prove tools never cross the owner boundary.
type scopedStore struct {
	fakeStore
	mems   map[int64][]memoryEntry
	hits   map[int64][]searchHit
	convs  map[int64]map[string]bool
	owners []int64
}

func newScopedStore() *scopedStore {
	return &scopedStore{mems: map[int64][]memoryEntry{}, hits: map[int64][]searchHit{},
		convs: map[int64]map[string]bool{}}
}

func (f *scopedStore) memories(_ context.Context, owner int64) ([]memoryEntry, error) {
	f.owners = append(f.owners, owner)
	return f.mems[owner], nil
}

func (f *scopedStore) addMemory(_ context.Context, owner int64, content, conversation string) (memoryEntry, error) {
	f.owners = append(f.owners, owner)
	if conversation != "" {
		if f.convs[owner] == nil || !f.convs[owner][conversation] {
			return memoryEntry{}, errInvalid
		}
	}
	e := memoryEntry{ID: randomID(), Content: content, Conversation: conversation, Created: time.Now(), Updated: time.Now()}
	f.mems[owner] = append([]memoryEntry{e}, f.mems[owner]...)
	return e, nil
}

func (f *scopedStore) search(_ context.Context, owner int64, query string) ([]searchHit, error) {
	f.owners = append(f.owners, owner)
	f.searchQ = query
	return f.hits[owner], nil
}

func toolByName(t *testing.T, tools []chat.Tool, name string) chat.Tool {
	t.Helper()
	for _, tool := range tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %s missing", name)
	return chat.Tool{}
}

func TestAgentToolsOwnerIsolation(t *testing.T) {
	db := newScopedStore()
	convA, convB := randomID(), randomID()
	db.convs[1001] = map[string]bool{convA: true}
	db.convs[1002] = map[string]bool{convB: true}
	db.mems[1001] = []memoryEntry{{ID: "m-a", Content: "A-secret-fact", Created: time.Now()}}
	db.mems[1002] = []memoryEntry{{ID: "m-b", Content: "B-secret-fact", Created: time.Now()}}
	db.hits[1001] = []searchHit{{Conversation: convA, Title: "A chat", Field: "question", Snippet: "A-hit", Updated: time.Now()}}
	db.hits[1002] = []searchHit{{Conversation: convB, Title: "B chat", Field: "question", Snippet: "B-hit", Updated: time.Now()}}

	s := testServer(t, db, "")
	toolsA := s.agentTools(1001, convA, false)
	if len(toolsA) != 3 {
		t.Fatal(toolsA)
	}
	ctx := context.Background()

	// memory_search returns only owner A's entries.
	out, err := toolByName(t, toolsA, "memory_search").Run(ctx, json.RawMessage(`{"query":"secret"}`))
	if err != nil || !strings.Contains(out, "A-secret-fact") || strings.Contains(out, "B-secret-fact") {
		t.Fatal("memory_search", out, err)
	}
	// Empty query lists recent memories, still owner-scoped.
	out, err = toolByName(t, toolsA, "memory_search").Run(ctx, json.RawMessage(`{}`))
	if err != nil || !strings.Contains(out, "A-secret-fact") || strings.Contains(out, "B-secret-fact") {
		t.Fatal("memory list", out, err)
	}
	// conversation_search returns only owner A's hits.
	out, err = toolByName(t, toolsA, "conversation_search").Run(ctx, json.RawMessage(`{"query":"hit"}`))
	if err != nil || !strings.Contains(out, "A-hit") || strings.Contains(out, "B-hit") || !strings.Contains(out, convA) {
		t.Fatal("conversation_search", out, err)
	}
	// memory_add stores under owner A with the current conversation.
	out, err = toolByName(t, toolsA, "memory_add").Run(ctx, json.RawMessage(`{"content":"new fact"}`))
	if err != nil || len(db.mems[1001]) != 2 || len(db.mems[1002]) != 1 {
		t.Fatal("memory_add", out, err, db.mems)
	}
	if db.mems[1001][0].Conversation != convA {
		t.Fatal("provenance", db.mems[1001][0])
	}
	// Bounds and ownership checks reject bad input before any write.
	for _, args := range []string{
		`{"content":""}`,
		`{"content":"` + strings.Repeat("x", 2001) + `"}`,
		`{"content":"ok","conversation_id":"not-an-id"}`,
		`{"content":"ok","conversation_id":"` + convB + `"}`, // B's conversation
		`{"content":"ok","extra":1}`,
	} {
		if _, err := toolByName(t, toolsA, "memory_add").Run(ctx, json.RawMessage(args)); err == nil {
			t.Fatal("accepted", args)
		}
	}
	if len(db.mems[1001]) != 2 || len(db.mems[1002]) != 1 {
		t.Fatal("rejected writes leaked", db.mems)
	}
	// Every store call carried owner 1001.
	for _, owner := range db.owners {
		if owner != 1001 {
			t.Fatal("cross-owner access", owner)
		}
	}
}

func TestInferToolsLoop(t *testing.T) {
	db := newScopedStore()
	db.mems[1001] = []memoryEntry{{ID: "m-a", Content: "user likes green tea", Created: time.Now()}}
	var bodies []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		if len(bodies) == 1 {
			if !strings.Contains(string(raw), `"tools"`) || !strings.Contains(string(raw), "memory_search") {
				t.Error("first round missing tools")
			}
			fmt.Fprint(w, `{"message":{"role":"assistant","content":"","tool_calls":[{"type":"function","function":{"name":"memory_search","arguments":{"query":"tea"}}}]},"done":true,"prompt_eval_count":10,"eval_count":5}`)
			return
		}
		if !strings.Contains(string(raw), `"role":"tool"`) || !strings.Contains(string(raw), "green tea") || strings.Contains(string(raw), `"tools"`) == false {
			t.Error("second round missing tool result")
		}
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"You like green tea."},"done":true,"prompt_eval_count":20,"eval_count":8}`)
	}))
	defer upstream.Close()
	s := testServer(t, db, upstream.URL)
	s.tools = true
	tr := &trace{ID: randomID(), Start: time.Now()}
	var deltas []string
	answer, err := s.infer(context.Background(), tr, 1001, nil, nil, "what tea?", "", func(p string) error {
		deltas = append(deltas, p)
		return nil
	}, nil, false)
	if err != nil || answer != "You like green tea." {
		t.Fatal(answer, err)
	}
	if len(bodies) != 2 {
		t.Fatal("rounds", len(bodies))
	}
	// SSE path: the final answer arrives as one delta.
	if len(deltas) != 1 || deltas[0] != answer {
		t.Fatal("deltas", deltas)
	}
	// Second request carries the tool exchange but no tools spec on the
	// final... actually tools are still offered until the answer round.
	if !strings.Contains(bodies[1], `"tool_name":"memory_search"`) {
		t.Fatal("tool result not echoed", bodies[1])
	}
	found := false
	for _, span := range tr.Spans {
		if span.Stage == "tools.loop" {
			found = true
		}
	}
	if !found {
		t.Fatal("missing tools.loop span", tr.Spans)
	}
}

func TestInferToolsFallbackOnProtocolError(t *testing.T) {
	var bodies []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		if strings.Contains(string(raw), `"tools"`) {
			http.Error(w, "old relay", 400)
			return
		}
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"plain answer"},"done":true}`)
	}))
	defer upstream.Close()
	s := testServer(t, &fakeStore{}, upstream.URL)
	s.tools = true
	tr := &trace{ID: randomID(), Start: time.Now()}
	answer, err := s.infer(context.Background(), tr, 1001, nil, nil, "hi", "", nil, nil, false)
	if err != nil || answer != "plain answer" {
		t.Fatal(answer, err)
	}
	if len(bodies) != 2 || strings.Contains(bodies[1], `"tools"`) {
		t.Fatal("fallback", bodies)
	}
}

func TestInferToolsDisabled(t *testing.T) {
	var bodies []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"ok"},"done":true}`)
	}))
	defer upstream.Close()
	s := testServer(t, &fakeStore{}, upstream.URL)
	// s.tools defaults to false in tests.
	tr := &trace{ID: randomID(), Start: time.Now()}
	if _, err := s.infer(context.Background(), tr, 1001, nil, nil, "hi", "", nil, nil, false); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 1 || strings.Contains(bodies[0], `"tools"`) {
		t.Fatal("tools sent while disabled", bodies)
	}
}
