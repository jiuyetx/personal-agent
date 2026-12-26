package chat

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestServiceReplyCommitsThroughStore(t *testing.T) {
	model := &fake{}
	svc := &Service{Model: model, ID: "svc"}
	answer, rev, err := svc.Reply(context.Background(), "hi", nil)
	if err != nil || answer != "OK" || rev != 1 {
		t.Fatal(answer, rev, err)
	}
	if _, _, err := svc.Reply(context.Background(), "again", nil); err != nil {
		t.Fatal(err)
	}
	if len(model.last.History) != 1 || model.last.History[0].Question != "hi" {
		t.Fatal(model.last)
	}
	if len(svc.snapshots()["svc"].History) != 2 {
		t.Fatal("temporary history not shared")
	}
	// Knowledge questions stay isolated: no history, no commit.
	if _, _, err := svc.Reply(context.Background(), "look", []Evidence{{ID: "e"}}); err != nil {
		t.Fatal(err)
	}
	if len(model.last.History) != 0 {
		t.Fatal("sources leaked into history")
	}
	if len(svc.snapshots()["svc"].History) != 2 {
		t.Fatal("isolated question was committed")
	}
}

func TestServiceAgentToolLoop(t *testing.T) {
	var rounds int
	chat := ToolChatFunc(func(_ context.Context, r ToolRequest) (ToolReply, error) {
		rounds++
		if rounds == 1 {
			return ToolReply{Calls: []ToolCall{{Name: "echo", Arguments: json.RawMessage(`{"x":1}`)}}}, nil
		}
		return ToolReply{Answer: "done"}, nil
	})
	ran := false
	svc := &Service{
		ID:    "tools",
		Model: funcModel{},
		Agent: &Agent{Chat: chat, Tools: []Tool{{
			Name: "echo", Description: "echo", ReadOnly: true,
			Parameters: json.RawMessage(`{"type":"object","properties":{"x":{"type":"integer"}},"required":["x"],"additionalProperties":false}`),
			Run: func(context.Context, json.RawMessage) (string, error) {
				ran = true
				return "echoed", nil
			},
		}}},
	}
	answer, rev, err := svc.Reply(context.Background(), "q", nil)
	if err != nil || answer != "done" || rev != 1 || !ran || rounds != 2 {
		t.Fatal(answer, rev, err, ran, rounds)
	}
}

type funcModel struct{}

func (funcModel) Complete(context.Context, Request) (string, error) {
	return "", errors.New("one-shot model must not be called")
}
