package webchat

import (
	"context"
	"embed"
	"fmt"
	"sort"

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

// ApplyMigrations runs every embedded migration in filename order. Each file
// executes as one simple-protocol statement batch, so a failure rolls back
// that file only.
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
	for _, name := range names {
		sql, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			return err
		}
		if _, err := db.Exec(ctx, string(sql)); err != nil {
			return fmt.Errorf("migration %s: %w", name, err)
		}
	}
	return nil
}
