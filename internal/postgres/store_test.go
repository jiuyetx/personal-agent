package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"personal-agent/internal/chat"
)

// Set PA_TEST_CONFIG explicitly. Writes synthetic rows to one new, isolated session.
func TestPostgres(t *testing.T) {
	path := os.Getenv("PA_TEST_CONFIG")
	if path == "" {
		t.Skip("set PA_TEST_CONFIG for a real database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := fmt.Sprintf("integration-%d", time.Now().UnixNano())
	t.Log("test session", id)
	for n := 0; n < 8; n++ {
		err := s.Commit(ctx, id, int64(n), &chat.Turn{Question: fmt.Sprint(n), Answer: "ok"})
		if err != nil {
			t.Fatal(err)
		}
	}
	snap, err := s.Load(ctx, id)
	if err != nil || snap.Revision != 8 || len(snap.History) != 6 || snap.History[0].Question != "2" || snap.History[5].Question != "7" {
		t.Fatal(snap, err)
	}
	other, err := s.Load(ctx, id+"-other")
	if err != nil || len(other.History) != 0 {
		t.Fatal(other, err)
	}
	// PostgreSQL text cannot contain NUL. A failed insert must roll back the revision bump.
	if err := s.Commit(ctx, id, 8, &chat.Turn{Question: "invalid\x00text", Answer: "no"}); err == nil {
		t.Fatal("expected insert failure")
	}
	results := make(chan error, 2)
	for n := 0; n < 2; n++ {
		go func() { results <- s.Commit(ctx, id, 8, &chat.Turn{Question: "parallel", Answer: "ok"}) }()
	}
	a, b := <-results, <-results
	if !(a == nil && errors.Is(b, chat.ErrConflict) || b == nil && errors.Is(a, chat.ErrConflict)) {
		t.Fatal(a, b)
	}
	if err := s.Commit(ctx, id, 9, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(ctx, id, 9, &chat.Turn{Question: "late", Answer: "discard"}); !errors.Is(err, chat.ErrConflict) {
		t.Fatal(err)
	}
	after, err := s.Load(ctx, id)
	if err != nil || len(after.History) != 0 || after.Revision != 10 {
		t.Fatal(after, err)
	}
	if err := s.Commit(ctx, id, 10, &chat.Turn{Question: "new", Answer: "new"}); err != nil {
		t.Fatal(err)
	}
	after, err = s.Load(ctx, id)
	if err != nil || len(after.History) != 1 || after.History[0].Question != "new" {
		t.Fatal(after, err)
	}
}
