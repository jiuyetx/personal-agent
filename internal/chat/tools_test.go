package chat

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type scriptedChat struct {
	rounds  []ToolReply
	err     error
	seen    []ToolRequest
	onRound func(int)
}

func (s *scriptedChat) CompleteTools(_ context.Context, r ToolRequest) (ToolReply, error) {
	s.seen = append(s.seen, r)
	i := len(s.seen) - 1
	if s.onRound != nil {
		s.onRound(i)
	}
	if s.err != nil {
		return ToolReply{}, s.err
	}
	if i >= len(s.rounds) {
		return ToolReply{Answer: "unexpected extra round"}, nil
	}
	return s.rounds[i], nil
}

func testTools() []Tool {
	return []Tool{
		{Name: "read_thing", Description: "read", ReadOnly: true,
			Parameters: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"],"additionalProperties":false}`),
			Run: func(_ context.Context, args json.RawMessage) (string, error) {
				var a struct{ ID string }
				_ = json.Unmarshal(args, &a)
				return "value:" + a.ID, nil
			}},
		{Name: "fail_thing", Description: "always fails",
			Run: func(context.Context, json.RawMessage) (string, error) { return "", errors.New("boom") }},
	}
}

func TestAgentRunsToolsAndAnswers(t *testing.T) {
	model := &scriptedChat{rounds: []ToolReply{
		{Calls: []ToolCall{{Name: "read_thing", Arguments: json.RawMessage(`{"id":"x"}`)}}},
		{Calls: []ToolCall{{Name: "missing_tool", Arguments: json.RawMessage(`{}`)}}},
		{Calls: []ToolCall{{Name: "fail_thing", Arguments: json.RawMessage(`{"bad"`)}}},
		{Answer: "final answer"},
	}}
	agent := &Agent{Chat: model, Tools: testTools()}
	got, err := agent.Reply(context.Background(), Request{Question: "q"})
	if err != nil || got != "final answer" {
		t.Fatal(got, err)
	}
	if len(model.seen) != 4 {
		t.Fatal("rounds", len(model.seen))
	}
	// Round 0 offers both tools; later rounds accumulate results.
	if len(model.seen[0].Tools) != 2 {
		t.Fatal("specs", model.seen[0].Tools)
	}
	results := model.seen[3].Results
	if len(results) != 3 {
		t.Fatal("results", results)
	}
	if results[0].Output != "value:x" || results[0].Failed {
		t.Fatal("tool output", results[0])
	}
	if !results[1].Failed || results[1].Output != "error: unknown tool" {
		t.Fatal("unknown tool", results[1])
	}
	if !results[2].Failed || !strings.Contains(results[2].Output, "error:") {
		t.Fatal("bad args should fail before Run", results[2])
	}
	// The failing tool's Run error is fed back, not fatal.
	model2 := &scriptedChat{rounds: []ToolReply{
		{Calls: []ToolCall{{Name: "fail_thing", Arguments: json.RawMessage(`{}`)}}},
		{Answer: "recovered"},
	}}
	if got, err := (&Agent{Chat: model2, Tools: testTools()}).Reply(context.Background(), Request{}); err != nil || got != "recovered" {
		t.Fatal(got, err)
	}
	if out := model2.seen[1].Results[0].Output; !strings.Contains(out, "boom") {
		t.Fatal("error not fed back", out)
	}
}

func TestAgentRoundLimitForcesAnswer(t *testing.T) {
	model := &scriptedChat{rounds: []ToolReply{
		{Calls: []ToolCall{{Name: "read_thing", Arguments: json.RawMessage(`{}`)}}},
		{Calls: []ToolCall{{Name: "read_thing", Arguments: json.RawMessage(`{}`)}}},
		{Answer: "done"},
	}}
	agent := &Agent{Chat: model, Tools: testTools(), MaxRounds: 2}
	got, err := agent.Reply(context.Background(), Request{})
	if err != nil || got != "done" {
		t.Fatal(got, err)
	}
	// MaxRounds=2: rounds 0,1 offer tools; round 2 is the forced tool-less round.
	if len(model.seen) != 3 {
		t.Fatal("rounds", len(model.seen))
	}
	if len(model.seen[2].Tools) != 0 {
		t.Fatal("final round must offer no tools")
	}
	if len(model.seen[2].Results) != 2 {
		t.Fatal("results", len(model.seen[2].Results))
	}
}

func TestAgentToolLoopError(t *testing.T) {
	always := ToolChatFunc(func(context.Context, ToolRequest) (ToolReply, error) {
		return ToolReply{Calls: []ToolCall{{Name: "read_thing", Arguments: json.RawMessage(`{}`)}}}, nil
	})
	agent := &Agent{Chat: always, Tools: testTools(), MaxRounds: 1}
	_, err := agent.Reply(context.Background(), Request{})
	if !errors.Is(err, ErrToolLoop) {
		t.Fatal(err)
	}
}

func TestAgentRejectsBadToolSet(t *testing.T) {
	for _, tools := range [][]Tool{
		{{Name: "Bad Name", Run: func(context.Context, json.RawMessage) (string, error) { return "", nil }}},
		{{Name: "dup", Run: func(context.Context, json.RawMessage) (string, error) { return "", nil }},
			{Name: "dup", Run: func(context.Context, json.RawMessage) (string, error) { return "", nil }}},
		{{Name: "ok", Parameters: json.RawMessage(`[1]`), Run: func(context.Context, json.RawMessage) (string, error) { return "", nil }}},
		{{Name: "ok"}}, // nil Run
	} {
		if _, err := (&Agent{Chat: &scriptedChat{}, Tools: tools}).Reply(context.Background(), Request{}); err == nil {
			t.Fatal("accepted invalid tools", tools)
		}
	}
}

func TestAgentResultTruncation(t *testing.T) {
	big := strings.Repeat("字", 9000)
	model := &scriptedChat{rounds: []ToolReply{
		{Calls: []ToolCall{{Name: "big", Arguments: json.RawMessage(`{}`)}}},
		{Answer: "ok"},
	}}
	agent := &Agent{Chat: model, Tools: []Tool{{Name: "big", Description: "d",
		Run: func(context.Context, json.RawMessage) (string, error) { return big, nil }}},
		MaxResultBytes: 4096, MaxTotalResultBytes: 4096}
	if _, err := agent.Reply(context.Background(), Request{}); err != nil {
		t.Fatal(err)
	}
	out := model.seen[1].Results[0].Output
	if len(out) > 4096+len("\n[truncated]") || !strings.HasSuffix(out, "[truncated]") {
		t.Fatal("not truncated", len(out))
	}
}

func TestAgentCapsCallsPerReply(t *testing.T) {
	calls := make([]ToolCall, 0, 6)
	for i := 0; i < 6; i++ {
		calls = append(calls, ToolCall{Name: "read_thing", Arguments: json.RawMessage(`{}`)})
	}
	model := &scriptedChat{rounds: []ToolReply{{Calls: calls}, {Answer: "ok"}}}
	agent := &Agent{Chat: model, Tools: testTools()}
	if _, err := agent.Reply(context.Background(), Request{}); err != nil {
		t.Fatal(err)
	}
	results := model.seen[1].Results
	if len(results) != 6 {
		t.Fatal(len(results))
	}
	if !results[3].Failed || results[3].Output != "error: too many tool calls in one reply" {
		t.Fatal("cap not applied", results[3])
	}
}

func TestToolProgressOnlyBeforeExecution(t *testing.T) {
	for _, stop := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		model := &scriptedChat{rounds: []ToolReply{
			{Calls: []ToolCall{{Name: "secret_unknown"}, {Name: "read_thing", Arguments: json.RawMessage("[]")}, {Name: "read_thing"}, {Name: "read_thing"}}},
			{Answer: "done"},
		}}
		var steps []string
		tools := testTools()
		tools[0].Run = func(context.Context, json.RawMessage) (string, error) {
			steps = append(steps, "run")
			return "secret_result", nil
		}
		agent := &Agent{Chat: model, Tools: tools, OnToolStart: func(name string) {
			steps = append(steps, name)
			if stop {
				cancel()
			}
		}}
		answer, err := agent.Reply(ctx, Request{})
		cancel()
		if stop {
			if !errors.Is(err, context.Canceled) || strings.Join(steps, ",") != "read_thing" {
				t.Fatal(err, steps)
			}
		} else if err != nil || answer != "done" || strings.Join(steps, ",") != "read_thing,run" {
			t.Fatal(err, answer, steps)
		}
	}
}

func TestAgentConcurrentReadOnlyToolsAndSerialSafety(t *testing.T) {
	// 1) Three Concurrent+ReadOnly tools execute in parallel, preserve exact call
	//    order, apply deterministic budget clipping, and recover cleanly from panic.
	entered := make(chan struct{}, 3)
	release := make(chan struct{})
	var active, maxActive atomic.Int32
	track := func(fn func(context.Context, json.RawMessage) (string, error)) func(context.Context, json.RawMessage) (string, error) {
		return func(ctx context.Context, raw json.RawMessage) (string, error) {
			cur := active.Add(1)
			for {
				prev := maxActive.Load()
				if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer active.Add(-1)
			return fn(ctx, raw)
		}
	}

	tools := []Tool{
		{Name: "read_a", Description: "read a", ReadOnly: true, Concurrent: true,
			Run: track(func(ctx context.Context, _ json.RawMessage) (string, error) {
				entered <- struct{}{}
				<-release
				return strings.Repeat("a", 12), nil
			})},
		{Name: "read_b", Description: "read b", ReadOnly: true, Concurrent: true,
			Run: track(func(ctx context.Context, _ json.RawMessage) (string, error) {
				entered <- struct{}{}
				<-release
				return strings.Repeat("b", 12), nil
			})},
		{Name: "read_panic", Description: "panicking read", ReadOnly: true, Concurrent: true,
			Run: track(func(ctx context.Context, _ json.RawMessage) (string, error) {
				entered <- struct{}{}
				<-release
				panic("synthetic read panic")
			})},
	}
	model := &scriptedChat{rounds: []ToolReply{
		{Calls: []ToolCall{
			{Name: "read_a", Arguments: json.RawMessage(`{}`)},
			{Name: "read_b", Arguments: json.RawMessage(`{}`)},
			{Name: "read_panic", Arguments: json.RawMessage(`{}`)},
		}},
		{Answer: "ok"},
	}}
	agent := &Agent{Chat: model, Tools: tools, MaxResultBytes: 10, MaxTotalResultBytes: 16}
	done := make(chan error, 1)
	go func() {
		_, err := agent.Reply(t.Context(), Request{Question: "q"})
		done <- err
	}()
	// All 3 concurrent tools must enter simultaneously before release!
	for i := 0; i < 3; i++ {
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatalf("only %d/3 read-only concurrent tools ran in parallel", i)
		}
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if maxActive.Load() < 2 {
		t.Fatalf("expected concurrent execution, maxActive=%d", maxActive.Load())
	}
	res := model.seen[1].Results
	if len(res) != 3 || res[0].Call.Name != "read_a" || res[1].Call.Name != "read_b" || res[2].Call.Name != "read_panic" {
		t.Fatalf("order mismatch: %+v", res)
	}
	// Deterministic budget clipping: read_a gets 10 bytes, read_b gets remaining 6 bytes.
	if res[0].Output != strings.Repeat("a", 10)+"\n[truncated]" {
		t.Fatalf("unexpected read_a clip: %q", res[0].Output)
	}
	if res[1].Output != strings.Repeat("b", 6)+"\n[truncated]" {
		t.Fatalf("unexpected read_b clip: %q", res[1].Output)
	}
	if !res[2].Failed || !strings.HasPrefix(res[2].Output, "error:") {
		t.Fatalf("panic not recovered cleanly: %+v", res[2])
	}

	// 2) Non-concurrent ReadOnly (e.g. device roundtrip) and write tools stay strictly serial.
	var serialActive, serialMax atomic.Int32
	var orderMu sync.Mutex
	var order []string
	serialRun := func(label string) func(context.Context, json.RawMessage) (string, error) {
		return func(ctx context.Context, _ json.RawMessage) (string, error) {
			cur := serialActive.Add(1)
			for {
				prev := serialMax.Load()
				if cur <= prev || serialMax.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
			orderMu.Lock()
			order = append(order, label)
			orderMu.Unlock()
			serialActive.Add(-1)
			return label, nil
		}
	}
	serialTools := []Tool{
		{Name: "device_like", Description: "interactive", ReadOnly: true, Concurrent: false, Run: serialRun("device")},
		{Name: "write_like", Description: "mutation", ReadOnly: false, Concurrent: true, Run: serialRun("write")},
	}
	model2 := &scriptedChat{rounds: []ToolReply{
		{Calls: []ToolCall{
			{Name: "device_like", Arguments: json.RawMessage(`{}`)},
			{Name: "write_like", Arguments: json.RawMessage(`{}`)},
			{Name: "device_like", Arguments: json.RawMessage(`{}`)},
		}},
		{Answer: "serial ok"},
	}}
	if got, err := (&Agent{Chat: model2, Tools: serialTools}).Reply(t.Context(), Request{}); err != nil || got != "serial ok" {
		t.Fatalf("serial tools failed: %q %v", got, err)
	}
	if serialMax.Load() != 1 || strings.Join(order, ",") != "device,write,device" {
		t.Fatalf("non-concurrent or write tools overlapped: max=%d order=%v", serialMax.Load(), order)
	}
}

func TestAgentDuplicateCallBlockedWithValidToolResult(t *testing.T) {
	var runs atomic.Int32
	tools := []Tool{
		{
			Name:        "read_thing",
			Description: "read",
			ReadOnly:    true,
			Parameters:  json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"string"}},"additionalProperties":false}`),
			Run: func(_ context.Context, _ json.RawMessage) (string, error) {
				runs.Add(1)
				return "ok-value", nil
			},
		},
	}
	// Round 1 uses differently ordered JSON keys for the same logical arguments.
	model := &scriptedChat{rounds: []ToolReply{
		{Calls: []ToolCall{{Name: "read_thing", Arguments: json.RawMessage(`{"b":"2","a":"1"}`)}}},
		{Calls: []ToolCall{{Name: "read_thing", Arguments: json.RawMessage(`{"a":"1","b":"2"}`)}}},
		{Answer: "reused prior result"},
	}}
	got, err := (&Agent{Chat: model, Tools: tools}).Reply(t.Context(), Request{Question: "q"})
	if err != nil || got != "reused prior result" {
		t.Fatalf("got=%q err=%v", got, err)
	}
	if runs.Load() != 1 {
		t.Fatalf("duplicate call should not re-execute Run: runs=%d", runs.Load())
	}
	// Must still preserve 1:1 ToolResult pairing for cmd/webchat-model contract.
	results := model.seen[2].Results
	if len(results) != 2 {
		t.Fatalf("expected 2 results for 2 calls, got %d", len(results))
	}
	if results[0].Failed || results[0].Output != "ok-value" {
		t.Fatalf("unexpected first result: %+v", results[0])
	}
	if !results[1].Failed || results[1].Call.Name != "read_thing" || !strings.Contains(results[1].Output, "duplicate") {
		t.Fatalf("blocked duplicate must return Failed ToolResult with matching call name: %+v", results[1])
	}
}

func TestAgentRetryCapAndTwoRoundStallCircuitBreaker(t *testing.T) {
	t.Run("TwoStalledRoundsForceFinalOfferNil", func(t *testing.T) {
		var failRuns atomic.Int32
		tools := []Tool{
			{
				Name:        "flaky_source",
				Description: "flaky",
				ReadOnly:    true,
				Run: func(_ context.Context, _ json.RawMessage) (string, error) {
					failRuns.Add(1)
					return "", errors.New("upstream timeout")
				},
			},
		}
		model := &scriptedChat{rounds: []ToolReply{
			{Calls: []ToolCall{{Name: "flaky_source", Arguments: json.RawMessage(`{}`)}}},
			{Calls: []ToolCall{{Name: "flaky_source", Arguments: json.RawMessage(`{}`)}}},
			{Answer: "数据源暂时不可用，以下是已知信息"},
		}}
		got, err := (&Agent{Chat: model, Tools: tools, MaxRounds: 6}).Reply(t.Context(), Request{Question: "q"})
		if err != nil || got != "数据源暂时不可用，以下是已知信息" {
			t.Fatalf("got=%q err=%v", got, err)
		}
		// Initial attempt + 1 retry = 2 runs, then stall breaker forces round 2 to offer=nil.
		if failRuns.Load() != 2 {
			t.Fatalf("failRuns = %d, want 2", failRuns.Load())
		}
		if len(model.seen) != 3 {
			t.Fatalf("expected 3 rounds total, got %d", len(model.seen))
		}
		if len(model.seen[2].Tools) != 0 {
			t.Fatalf("round 2 must have offer=nil after 2 stalled rounds, got %d tools", len(model.seen[2].Tools))
		}
	})

	t.Run("ThirdAttemptForSameFailedSignatureBlockedLocally", func(t *testing.T) {
		var failRuns atomic.Int32
		tools := []Tool{
			{
				Name:        "flaky_source",
				Description: "flaky",
				ReadOnly:    true,
				Run: func(_ context.Context, _ json.RawMessage) (string, error) {
					failRuns.Add(1)
					return "", errors.New("timeout")
				},
			},
			{
				Name:        "alt_source",
				Description: "alt",
				ReadOnly:    true,
				Parameters:  json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}},"additionalProperties":false}`),
				Run: func(_ context.Context, args json.RawMessage) (string, error) {
					return "alt:" + string(args), nil
				},
			},
		}
		model := &scriptedChat{rounds: []ToolReply{
			{Calls: []ToolCall{{Name: "flaky_source", Arguments: json.RawMessage(`{}`)}}},
			{Calls: []ToolCall{{Name: "alt_source", Arguments: json.RawMessage(`{"q":"1"}`)}}},
			{Calls: []ToolCall{{Name: "flaky_source", Arguments: json.RawMessage(`{}`)}}},
			{Calls: []ToolCall{{Name: "flaky_source", Arguments: json.RawMessage(`{}`)}}},
			{Answer: "done"},
		}}
		got, err := (&Agent{Chat: model, Tools: tools, MaxRounds: 6}).Reply(t.Context(), Request{Question: "q"})
		if err != nil || got != "done" {
			t.Fatalf("got=%q err=%v", got, err)
		}
		if failRuns.Load() != 2 {
			t.Fatalf("flaky_source should run at most twice (initial + 1 retry), got %d", failRuns.Load())
		}
		res := model.seen[4].Results
		if len(res) != 4 || !res[3].Failed || !strings.Contains(res[3].Output, "retry limit") {
			t.Fatalf("expected 3rd attempt locally blocked with retry limit error: %+v", res)
		}
	})
}
