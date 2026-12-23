package chat

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

type fake struct {
	last Request
	err  error
}

func (f *fake) Complete(ctx context.Context, r Request) (string, error) {
	f.last = r
	return "OK", f.err
}

func TestSessionHistory(t *testing.T) {
	model := &fake{}
	s := Session{Model: model}
	for i := 0; i < 8; i++ {
		if _, err := s.Reply(context.Background(), fmt.Sprint(i), nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(model.last.History) != 6 || model.last.History[0].Question != "1" {
		t.Fatal(model.last)
	}
	model.err = errors.New("test")
	if _, err := s.Reply(context.Background(), "failed", nil); err == nil {
		t.Fatal("expected error")
	}
	model.err = nil
	if _, err := s.Reply(context.Background(), "private", []Evidence{{ID: "ref"}}); err != nil {
		t.Fatal(err)
	}
	if len(model.last.History) != 0 {
		t.Fatal("knowledge call included chat history")
	}
	if _, err := s.Reply(context.Background(), "next", nil); err != nil {
		t.Fatal(err)
	}
	if len(model.last.History) != 6 || model.last.History[5].Question != "7" {
		t.Fatal("failed or private turn retained")
	}
	if err := s.Reset(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reply(context.Background(), "again", nil); err != nil || len(model.last.History) != 0 {
		t.Fatal(err, model.last)
	}
}
