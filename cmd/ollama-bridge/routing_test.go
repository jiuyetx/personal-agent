package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/observe"
)

func TestGatewayRoutesAndReportsBothAttempts(t *testing.T) {
	t.Setenv("PA_FAST_MODEL", "light")
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Model string }
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("invalid request")
		}
		if req.Model == "light" {
			w.WriteHeader(404)
			return
		}
		if req.Model != "main" {
			t.Error("unknown model")
		}
		fmt.Fprint(w, `{"message":{"content":"ok"},"prompt_eval_count":88,"eval_count":7}`)
	}))
	defer local.Close()
	gate := httptest.NewServer(handler(config{Peer: "127.0.0.1", Key: "unit", Model: "main"}, local.URL))
	defer gate.Close()
	b := chat.Bridge{URL: gate.URL, Key: "unit"}
	for _, q := range []string{"你好", "分析这个问题"} {
		ctx := observe.New(t.Context(), "wechat", "", time.Now())
		got, err := b.Complete(ctx, chat.Request{Question: q})
		if err != nil || got != "ok" {
			t.Fatal(got, err)
		}
		calls := observe.Snapshot(ctx, 200).Calls
		if q == "你好" && (len(calls) != 2 || calls[0].Tier != "fast" || calls[0].Failure != "not_ready" || !calls[1].Fallback) {
			t.Fatal(calls)
		}
		if q != "你好" && len(calls) != 1 {
			t.Fatal(calls)
		}
		last := calls[len(calls)-1]
		if !last.OK || last.Estimated || last.Input != 88 || last.Output != 7 || last.Tier != "primary" {
			t.Fatal(last)
		}
	}
}

func TestGatewayRespectsRateLimitAndRetriesInvalidToolOnce(t *testing.T) {
	t.Setenv("PA_FAST_MODEL", "light")
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string
			Tools []json.RawMessage
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("invalid request")
			w.WriteHeader(400)
			return
		}
		switch {
		case len(req.Tools) == 0:
			w.WriteHeader(http.StatusTooManyRequests)
		case req.Model == "light":
			fmt.Fprint(w, `{"message":{"content":"invalid tool call"}}`)
		case req.Model == "main":
			fmt.Fprint(w, `{"message":{"tool_calls":[{"function":{"name":"search_notes","arguments":{"query":"茶会"}}}]}}`)
		default:
			t.Error("unexpected model")
		}
	}))
	defer local.Close()
	gate := httptest.NewServer(handler(config{Peer: "127.0.0.1", Key: "test", Model: "main"}, local.URL))
	defer gate.Close()
	b := chat.Bridge{URL: gate.URL, Key: "test"}
	ctx := observe.New(t.Context(), "wechat", "", time.Now())
	_, err := b.Complete(ctx, chat.Request{Question: "你好"})
	calls := observe.Snapshot(ctx, 200).Calls
	if err != chat.Busy || len(calls) != 1 || calls[0].Tier != "fast" || calls[0].Failure != "busy" {
		t.Fatal("admission failure should not retry", err, calls)
	}
	ctx = observe.New(t.Context(), "wechat", "", time.Now())
	text, err := b.Complete(ctx, chat.Request{Question: "茶会在哪里？", PlanSearch: true})
	calls = observe.Snapshot(ctx, 200).Calls
	if text != "茶会" || err != nil || len(calls) != 2 || calls[0].Failure != "invalid" || calls[0].Tier != "fast" || calls[1].Tier != "primary" || !calls[1].Fallback || !calls[1].OK {
		t.Fatal("invalid tool call must be discarded before fallback", err, calls)
	}
}
