package webchat

import (
	"context"
	"sort"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

type recordedExec struct {
	statements []string
	err        error
}

func (r *recordedExec) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	r.statements = append(r.statements, sql)
	return pgconn.CommandTag{}, r.err
}

func TestApplyMigrationsOrder(t *testing.T) {
	rec := &recordedExec{}
	if err := ApplyMigrations(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	entries, _ := migrationFiles.ReadDir("migrations")
	if len(rec.statements) != len(entries) {
		t.Fatalf("expected %d migrations, got %d", len(entries), len(rec.statements))
	}
	var names []string
	for i, sql := range rec.statements {
		if sql == "" {
			t.Fatalf("migration %d is empty", i)
		}
	}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for i, name := range names {
		raw, _ := migrationFiles.ReadFile("migrations/" + name)
		if rec.statements[i] != string(raw) {
			t.Fatalf("migration %d out of order", i)
		}
	}
}

func TestApplyMigrationsStopsOnError(t *testing.T) {
	rec := &recordedExec{err: context.DeadlineExceeded}
	if err := ApplyMigrations(context.Background(), rec); err == nil {
		t.Fatal("expected error")
	}
	if len(rec.statements) != 1 {
		t.Fatalf("expected stop after first failure, got %d", len(rec.statements))
	}
}
