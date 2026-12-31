package webchat

import (
	"context"
	"sort"
	"strings"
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
	if len(rec.statements) != 1 {
		t.Fatalf("expected one atomic batch, got %d", len(rec.statements))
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
	var expected []string
	for _, name := range names {
		raw, _ := migrationFiles.ReadFile("migrations/" + name)
		expected = append(expected, string(raw))
	}
	if rec.statements[0] != strings.Join(expected, "\n") {
		t.Fatal("migrations missing or out of order")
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

func TestMigrationRejectsExplicitCommit(t *testing.T) {
	rec := &recordedExec{}
	if err := applyMigrationSet(context.Background(), rec, []string{"SELECT 1;", " COMMIT;"}); err == nil || len(rec.statements) != 0 {
		t.Fatal("explicit transaction control bypassed atomic batch")
	}
}
