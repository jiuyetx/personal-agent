package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"personal-agent/internal/chat"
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
