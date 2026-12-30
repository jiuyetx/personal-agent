package chat

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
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
