package postgres

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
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
	sql, err := os.ReadFile("../../migrations/015_google.sql")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err = pool.Exec(ctx, string(sql)); err != nil {
			t.Fatal(err)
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
}
