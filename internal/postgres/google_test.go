package postgres

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"personal-agent/internal/google"
)

// Only opt in with a fresh, disposable cluster on a local Unix socket. Creation
// deliberately fails if either the application role or schema already exists.
func TestGooglePostgres(t *testing.T) {
	socket := os.Getenv("PA_GOOGLE_TEST_SOCKET")
	if socket == "" {
		t.Skip("set PA_GOOGLE_TEST_SOCKET for an empty isolated PostgreSQL cluster")
	}
	if !filepath.IsAbs(socket) || !strings.HasPrefix(filepath.Base(socket), "pa-google-pg.") {
		t.Fatal("expected disposable postgres socket")
	}
	cfg, err := pgxpool.ParseConfig("user=postgres database=postgres sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Host = socket
	cfg.ConnConfig.Port = 5432
	cfg.ConnConfig.Fallbacks = nil
	cfg.MaxConns = 1
	ctx := context.Background()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err = pool.Exec(ctx, "CREATE ROLE personal_agent; CREATE SCHEMA agent; GRANT USAGE ON SCHEMA agent TO personal_agent"); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, "RESET ROLE; DROP SCHEMA agent CASCADE; DROP ROLE personal_agent")
	for _, name := range []string{"015_google.sql", "016_google_workflow.sql"} {
		sql, err := os.ReadFile("../../migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err = pool.Exec(ctx, string(sql)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err = pool.Exec(ctx, "SET ROLE personal_agent"); err != nil {
		t.Fatal(err)
	}
	s := Store{pool: pool}
	if e := s.GoogleSave(ctx, "a", 0, []byte("cipher")); e != nil {
		t.Fatal(e)
	}
	if e := s.GoogleSave(ctx, "a", 0, []byte("stale")); e == nil {
		t.Fatal("duplicate insert")
	}
	if e := s.GoogleSave(ctx, "a", 1, []byte("rotated")); e != nil {
		t.Fatal(e)
	}
	if e := s.GoogleSave(ctx, "a", 1, []byte("stale")); e == nil {
		t.Fatal("stale revision")
	}
	if raw, rev, e := s.GoogleLoad(ctx, "a"); e != nil || rev != 2 || string(raw) != "rotated" {
		t.Fatal(rev, e)
	}
	if raw, rev, e := s.GoogleLoad(ctx, "b"); e != nil || rev != 0 || raw != nil {
		t.Fatal("account leakage")
	}
	if e := s.GoogleAudit(ctx, "a", "run1", "gmail.summary", "ok", 25); e != nil {
		t.Fatal(e)
	}
	if trace, e := s.GoogleTrace(ctx, "a"); e != nil || !strings.Contains(trace, "gmail.summary · ok · 25 ms") {
		t.Fatal(trace, e)
	}
	if trace, e := s.GoogleTrace(ctx, "b"); e != nil || strings.Contains(trace, "run1") {
		t.Fatal("trace leakage")
	}

	valid := google.Event{ID: "1234567890abcdef", Stage: "llm", Outcome: "invalid", Phase: "generating", ElapsedMS: 11000}
	bad := valid
	bad.Stage = "not-a-stage"
	if e := s.GoogleTransition(ctx, "a", 2, []byte("must-roll-back"), bad); e == nil {
		t.Fatal("accepted unknown stage")
	}
	if raw, rev, e := s.GoogleLoad(ctx, "a"); e != nil || rev != 2 || string(raw) != "rotated" {
		t.Fatal("event and state were not atomic", rev, e)
	}
	for rev := int64(2); rev < 7; rev++ {
		if err := s.GoogleTransition(ctx, "a", rev, []byte("check-point"), valid); err != nil {
			t.Fatal(err)
		}
		if err := s.GoogleTransition(ctx, "a", rev, []byte("stale"), valid); err == nil {
			t.Fatal("stale transition")
		}
	}
	trace, err := s.GoogleWorkflowTrace(ctx, "a", valid.ID)
	if err != nil || strings.Count(trace, "llm · invalid · generating") != 5 {
		t.Fatal(trace, err)
	}
	health, err := s.GoogleWorkflowHealth(ctx, "a")
	if err != nil || len(health) != 1 || health[0].Count != 5 || !health[0].FailureAlert() || !health[0].LatencyAlert() {
		t.Fatal(health, err)
	}
	other, err := s.GoogleWorkflowTrace(ctx, "b", valid.ID)
	if err != nil || strings.Contains(other, "invalid") {
		t.Fatal(other, err)
	}
	if _, err = pool.Exec(ctx, "DELETE FROM agent.google_workflow_events"); err == nil {
		t.Fatal("service role can mutate historical events")
	}
}
