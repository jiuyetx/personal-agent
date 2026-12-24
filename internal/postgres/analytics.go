package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"personal-agent/internal/analytics"
	"personal-agent/internal/learning"
)

func (s *Store) LearningMetrics(ctx context.Context, scope learning.Scope, q analytics.Query, asOf time.Time) (analytics.Counts, error) {
	stmt, args, err := analytics.Compile(scope, q, asOf)
	if err != nil {
		return analytics.Counts{}, err
	}
	var counts analytics.Counts
	err = s.readLearning(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, stmt, args...).Scan(&counts.Due, &counts.Completed, &counts.OnTime, &counts.Late, &counts.Carried, &counts.Carries)
	})
	return counts, err
}

func (s *Store) LearningTable(ctx context.Context, scope learning.Scope, q analytics.Query, asOf time.Time) (analytics.Table, error) {
	stmt, args, err := analytics.CompileTable(scope, q, asOf)
	if err != nil {
		return analytics.Table{}, err
	}
	var table analytics.Table
	err = s.readLearning(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r analytics.Row
			if err := rows.Scan(&r.Label, &r.Due, &r.Completed, &r.OnTime, &r.Late, &r.Carried, &r.Carries); err != nil {
				return err
			}
			table.Rows = append(table.Rows, r)
		}
		return rows.Err()
	})
	if len(table.Rows) > analytics.TableLimit {
		table.Rows = table.Rows[:analytics.TableLimit]
		table.Truncated = true
	}
	return table, err
}

func (s *Store) readLearning(ctx context.Context, read func(context.Context, pgx.Tx) error) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '5s'"); err != nil {
			return err
		}
		return read(ctx, tx)
	})
}
