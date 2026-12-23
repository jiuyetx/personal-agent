package chat

import (
	"context"
	"errors"
	"testing"
)

type fakeStore struct {
	snapshot       Snapshot
	loads, commits int
	fail           bool
}

func (f *fakeStore) Load(_ context.Context, _ string) (Snapshot, error) {
	f.loads++
	if f.fail {
		return Snapshot{}, errors.New("offline")
	}
	return f.snapshot, nil
}

func (f *fakeStore) Commit(_ context.Context, _ string, v int64, t *Turn) error {
	f.commits++
	if v != f.snapshot.Revision {
		return ErrConflict
	}
	f.snapshot.Revision++
	if t == nil {
		f.snapshot.History = nil
	} else {
		f.snapshot.History = append(f.snapshot.History, *t)
	}
	return nil
}

func TestPersistentSession(t *testing.T) {
	ctx := context.Background()
	m := &fake{}
	db := &fakeStore{}
	first := Session{Model: m, Store: db, ID: "a"}
	if _, err := first.Reply(ctx, "first", nil); err != nil {
		t.Fatal(err)
	}
	second := Session{Model: m, Store: db, ID: "a"}
	if _, err := second.Reply(ctx, "second", nil); err != nil {
		t.Fatal(err)
	}
	if len(m.last.History) != 1 || m.last.History[0].Question != "first" {
		t.Fatal(m.last)
	}
	if _, err := second.Reply(ctx, "kb", []Evidence{{ID: "ref"}}); err != nil {
		t.Fatal(err)
	}
	if len(m.last.History) != 0 || db.loads != 2 || db.commits != 2 {
		t.Fatal("knowledge calls must bypass storage")
	}
	m.err = errors.New("upstream failure")
	if _, err := second.Reply(ctx, "failed", nil); err == nil || db.commits != 2 {
		t.Fatal("failed model turn was committed")
	}
	if err := second.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	if snap, err := first.Load(ctx); err != nil || len(snap.History) != 0 {
		t.Fatal("other session did not see reset")
	}
	m.err = nil
	db.fail = true
	if _, err := second.Reply(ctx, "offline", nil); err == nil || m.last.Question == "offline" {
		t.Fatal("must not fall back silently")
	}
}
