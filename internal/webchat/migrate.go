package webchat

import (
	"context"
	"embed"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// Migrations are idempotent and applied by `webchat migrate` as the database
// superuser before the service restarts. The application role never runs DDL.
//
//go:embed migrations/*.sql
var migrationFiles embed.FS

type execer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// Explicit transaction statements would break the atomic simple-query
// batch. Conservatively reject them even inside SQL dollar-quoted bodies.
var migrationTransactionControl = regexp.MustCompile(`(?im)^\s*(begin|commit|rollback|abort|end)\s*;`)

// ApplyMigrations runs every embedded migration in filename order as one
// simple-query batch. PostgreSQL executes that batch in one implicit
// transaction; an error in any file rolls back every preceding file.
func ApplyMigrations(ctx context.Context, db execer) error {
	entries, err := migrationFiles.ReadDir("migrations")
	if err != nil {
		return err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var files []string
	for _, name := range names {
		sql, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			return err
		}
		files = append(files, string(sql))
	}
	return applyMigrationSet(ctx, db, files)
}

func applyMigrationSet(ctx context.Context, db execer, files []string) error {
	for _, file := range files {
		if migrationTransactionControl.MatchString(file) {
			return fmt.Errorf("atomic webchat migrations: explicit transaction control")
		}
	}
	// With no arguments pgx uses the simple protocol, which preserves the
	// single implicit transaction for this entire multi-statement query.
	if _, err := db.Exec(ctx, strings.Join(files, "\n")); err != nil {
		return fmt.Errorf("atomic webchat migrations: %w", err)
	}
	return nil
}
