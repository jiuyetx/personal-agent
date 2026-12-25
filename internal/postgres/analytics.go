package postgres

import (
	"context"
	"errors"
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
		return tx.QueryRow(ctx, stmt, args...).Scan(&counts.Due, &counts.Completed, &counts.OnTime, &counts.Late, &counts.Carried, &counts.Carries,
			&counts.PlannedMinutes, &counts.PlannedCount, &counts.ActualMinutes, &counts.TimedCount)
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
			if err := rows.Scan(&r.Label, &r.Due, &r.Completed, &r.OnTime, &r.Late, &r.Carried, &r.Carries,
				&r.PlannedMinutes, &r.PlannedCount, &r.ActualMinutes, &r.TimedCount); err != nil {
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

// LearningWeekMetrics reads the optional independent SQL projection used to
// reconcile weekly totals. The online report still supports pre-013 installs.
func (s *Store) LearningWeekMetrics(ctx context.Context, scope learning.Scope, week, asOf time.Time) (analytics.Counts, error) {
	if scope.Owner == "" || week.IsZero() || asOf.IsZero() {
		return analytics.Counts{}, analytics.ErrQuery
	}
	var counts analytics.Counts
	err := s.readLearning(ctx, func(ctx context.Context, tx pgx.Tx) error {
		// true makes these settings local to the transaction, including on rollback.
		if _, err := tx.Exec(ctx, `SELECT set_config('learning.owner',$1,true),
			set_config('learning.project',$2,true),set_config('learning.as_of',$3,true)`,
			scope.Owner, scope.Project, asOf.UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT due,completed,on_time,late,carried,carries,
			       planned_minutes,planned_count,actual_minutes,timed_count
			FROM learning.weekly_progress
			WHERE session_id=$1 AND project=$2 AND week_start=$3::text::date`,
			scope.Owner, scope.Project, learning.WeekStart(week).Format(time.DateOnly)).Scan(
			&counts.Due, &counts.Completed, &counts.OnTime, &counts.Late, &counts.Carried, &counts.Carries,
			&counts.PlannedMinutes, &counts.PlannedCount, &counts.ActualMinutes, &counts.TimedCount)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return counts, err
}
