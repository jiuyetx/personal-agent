package main

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/observe"
)

// Run with PA_ROUTE_LIVE=1. No configured bridge key, user data or vault needed.
func TestGatewayDualQwenLive(t *testing.T) {
	if os.Getenv("PA_ROUTE_LIVE") != "1" {
		t.Skip("requires both local Ollama generation models")
	}
	cfg := config{Peer: "127.0.0.1", Key: "synthetic", Model: "qwen3.6:35b"}
	gate := httptest.NewServer(handler(cfg, "http://127.0.0.1:11434"))
	defer gate.Close()
	bridge := chat.Bridge{URL: gate.URL, Key: cfg.Key}
	for _, tc := range []struct {
		name, fast, question, tier string
		attempts                   int
	}{
		{"short", "qwen3.5:4b", "只回复数字 17", "fast", 1},
		{"complex", "qwen3.5:4b", "分析 10+7，只回复数字。", "primary", 1},
		{"unavailable", "pa-missing-model:local-test", "只回复数字 17", "primary", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PA_FAST_MODEL", tc.fast)
			ctx := observe.New(t.Context(), "wechat", "", time.Now())
			answer, err := bridge.Complete(ctx, chat.Request{Question: tc.question})
			calls := observe.Snapshot(ctx, 200).Calls
			if err != nil || !strings.Contains(answer, "17") || len(calls) != tc.attempts {
				t.Fatalf("answer valid=%t, error=%v, calls=%+v", strings.Contains(answer, "17"), err, calls)
			}
			last := calls[len(calls)-1]
			if !last.OK || last.Estimated || last.Input < 1 || last.Output < 1 || last.Tier != tc.tier || last.Fallback != (tc.attempts == 2) {
				t.Fatalf("wrong route or usage: %+v", calls)
			}
			if tc.attempts == 2 && (calls[0].Tier != "fast" || calls[0].Failure != "not_ready") {
				t.Fatalf("expected unavailable fast model: %+v", calls)
			}
			t.Logf("%s: %d attempt(s), %d ms on %s, %d input / %d output tokens", tc.name, len(calls), last.Duration/1000, last.Tier, last.Input, last.Output)
		})
	}
}

// The small model also has to produce native tool calls and schema-constrained
// output. A successful short chat alone cannot establish that capability.
func TestGatewayQwenStagesLive(t *testing.T) {
	if os.Getenv("PA_ROUTE_LIVE") != "1" {
		t.Skip("requires both local Ollama generation models")
	}
	t.Setenv("PA_FAST_MODEL", "qwen3.5:4b")
	cfg := config{Peer: "127.0.0.1", Key: "synthetic", Model: "qwen3.6:35b"}
	gate := httptest.NewServer(handler(cfg, "http://127.0.0.1:11434"))
	defer gate.Close()
	bridge := chat.Bridge{URL: gate.URL, Key: cfg.Key}
	history := []chat.Turn{{Question: "茶会定在松树厅。", Answer: "茶会在松树厅举行。"}}
	for _, tc := range []struct {
		name, tier, want string
		req              chat.Request
	}{
		{"rewrite", "fast", "茶会", chat.Request{Question: "请搜索茶会笔记", PlanSearch: true}},
		{"choose", "fast", "search_notes", chat.Request{Question: "检索茶会笔记，可用工具仅有 search_notes", Stage: "choose"}},
		{"summarize", "fast", "松树厅", chat.Request{Question: "概括活动和地点", Stage: "summarize", History: history}},
		{"context", "primary", "松树厅", chat.Request{Question: "茶会地点在哪里？只回复地点。", History: history}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := observe.New(t.Context(), "wechat", "", time.Now())
			answer, err := bridge.Complete(ctx, tc.req)
			calls := observe.Snapshot(ctx, 200).Calls
			if err != nil || !strings.Contains(answer, tc.want) || len(calls) != 1 || !calls[0].OK || calls[0].Tier != tc.tier || calls[0].Reason != tc.name || calls[0].Estimated {
				t.Fatalf("%s: answer=%q err=%v attempts=%+v", tc.name, answer, err, calls)
			}
			t.Logf("%s on %s: %d ms, %d input / %d output tokens", tc.name, tc.tier, calls[0].Duration/1000, calls[0].Input, calls[0].Output)
		})
	}
}
