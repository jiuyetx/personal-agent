package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"personal-agent/internal/chat"
	"personal-agent/internal/planner"
	"strings"
	"testing"
)

func TestGateway(t *testing.T) {
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			Model    string
			Messages []message
		}
		if r.URL.Path != "/api/chat" || json.NewDecoder(r.Body).Decode(&p) != nil || p.Model != "qwen3.6:35b" || len(p.Messages) != 4 {
			t.Error("wrong local request")
		}
		w.Write([]byte(`{"message":{"content":"通过"}}`))
	}))
	defer local.Close()
	cfg := config{Peer: "127.0.0.1", Key: "secret", Model: "qwen3.6:35b"}
	gate := httptest.NewServer(handler(cfg, local.URL))
	defer gate.Close()
	b := chat.Bridge{URL: gate.URL, Key: "secret"}
	text, e := b.Complete(t.Context(), chat.Request{Question: "测试", History: []chat.Turn{{Question: "问题", Answer: "回答"}}})
	if e != nil || text != "通过" {
		t.Fatalf("%v %s", e, text)
	}
	b.Key = "wrong"
	if _, e = b.Complete(t.Context(), chat.Request{Question: "test"}); e != chat.Offline {
		t.Fatal(e)
	}
	r := httptest.NewRequest("POST", "/api/pull", nil)
	r.Header.Set("Authorization", "Bearer secret")
	for peer, status := range map[string]int{"127.0.0.1:111": 404, "10.0.0.1:111": 403} {
		r.RemoteAddr = peer
		w := httptest.NewRecorder()
		handler(cfg, local.URL).ServeHTTP(w, r)
		if w.Code != status {
			t.Fatal(w.Code)
		}
	}
}

func TestGatewayStream(t *testing.T) {
	var streamed bool
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			Stream bool `json:"stream"`
		}
		if json.NewDecoder(r.Body).Decode(&p) != nil {
			t.Error("bad upstream request")
		}
		streamed = p.Stream
		if !p.Stream {
			w.Write([]byte(`{"message":{"content":"q","tool_calls":[{"function":{"name":"search_memory","arguments":{"query":"q"}}}]}}`))
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Write([]byte(`{"message":{"role":"assistant","content":"你"},"done":false}` + "\n" +
			`{"message":{"role":"assistant","content":"好"},"done":false}` + "\n" +
			`{"message":{"role":"assistant","content":""},"done":true,"prompt_eval_count":9,"eval_count":3}` + "\n"))
	}))
	defer local.Close()
	gate := httptest.NewServer(handler(config{Peer: "127.0.0.1", Key: "k", Model: "m"}, local.URL))
	defer gate.Close()
	b := chat.Bridge{URL: gate.URL, Key: "k"}
	var deltas []string
	ctx := chat.WithDelta(t.Context(), func(s string) { deltas = append(deltas, s) })
	text, err := b.Complete(ctx, chat.Request{Question: "hi"})
	if err != nil || text != "你好" {
		t.Fatalf("%v %q", err, text)
	}
	if !streamed {
		t.Fatal("stream not forwarded upstream")
	}
	if strings.Join(deltas, "") != "你好" {
		t.Fatal(deltas)
	}
	// Structured stages never request a stream even with a sink attached.
	streamed = false
	if _, err = b.Complete(ctx, chat.Request{Question: "q", PlanMemory: true}); err != nil {
		t.Fatal(err)
	}
	if streamed {
		t.Fatal("plan stage streamed")
	}
}

func TestOnlyOneSearchToolAllowed(t *testing.T) {
	for _, tc := range []struct{ calls, want string }{
		{`[{"function":{"name":"search_notes","arguments":{"query":"茶会"}}}]`, "茶会"},
		{`[{"function":{"name":"shell","arguments":{"query":"茶会"}}}]`, ""},
		{`[{"function":{"name":"search_notes","arguments":{"query":"茶会"}}},{"function":{"name":"search_notes","arguments":{"query":"归档"}}}]`, ""},
		{`[]`, ""},
	} {
		local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var p struct {
				Tools []struct{ Function struct{ Name string } }
			}
			if json.NewDecoder(r.Body).Decode(&p) != nil || len(p.Tools) != 1 || p.Tools[0].Function.Name != "search_notes" {
				t.Error("bad tool list")
			}
			w.Write([]byte(`{"message":{"content":"untrusted","tool_calls":` + tc.calls + `}}`))
		}))
		gate := httptest.NewServer(handler(config{Peer: "127.0.0.1", Key: "test"}, local.URL))
		got, e := (chat.Bridge{URL: gate.URL, Key: "test"}).Complete(t.Context(), chat.Request{Question: "茶会在哪？", PlanSearch: true})
		gate.Close()
		local.Close()
		if e != nil || got != tc.want {
			t.Fatal(got, e)
		}
	}
}

func TestArchiveBoundary(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(gateway(config{Peer: "127.0.0.1", Key: "good"}, "", dir))
	defer srv.Close()
	b := chat.Bridge{URL: srv.URL, Key: "bad"}
	doc := planner.Document{ID: "112233445566", Date: "2026-12-24", Outline: planner.Outline{Title: "测试", Steps: []planner.Step{{Task: "计划 [[注入]]", Minutes: 10}}}}
	if planner.Deliver(t.Context(), b, doc) == nil {
		t.Fatal("unauthorized")
	}
	b.Key = "good"
	for n := 0; n < 2; n++ {
		if e := planner.Deliver(t.Context(), b, doc); e != nil {
			t.Fatal(e)
		}
	}
	folder := filepath.Join(dir, planner.Folder)
	files, e := os.ReadDir(folder)
	if e != nil || len(files) != 1 {
		t.Fatal(files, e)
	}
	path := filepath.Join(folder, doc.Filename())
	data, e := os.ReadFile(path)
	if e != nil || strings.Contains(string(data), "[[") || !strings.Contains(string(data), "- [ ]") {
		t.Fatal(string(data), e)
	}
	if e = os.WriteFile(path, []byte("我的笔记"), 0600); e != nil {
		t.Fatal(e)
	}
	if planner.Deliver(t.Context(), b, doc) != planner.ErrConflict {
		t.Fatal("expected conflict")
	}
	data, e = os.ReadFile(path)
	if e != nil || string(data) != "我的笔记" {
		t.Fatal("overwrote user content")
	}
	doc.ID = "../outside"
	if planner.Deliver(t.Context(), b, doc) == nil {
		t.Fatal("path traversal")
	}
}
