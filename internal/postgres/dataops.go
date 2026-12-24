package postgres

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"personal-agent/internal/learning"
)

type LearningQualitySnapshot struct {
	State          []byte
	Events         []learning.Event
	DuplicatedKeys int
	TooMany        bool
}

// LearningQuality reads the independent plan snapshot and event log at one
// repeatable-read boundary. Sampling only a tail would hide missing ancestors.
func (s *Store) LearningQuality(ctx context.Context, scope learning.Scope, at time.Time) (LearningQualitySnapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var result LearningQualitySnapshot
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT data FROM agent.wechat_state WHERE session_id=$1`, scope.Owner).Scan(&result.State); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT sequence,data FROM agent.learning_report_events
			WHERE session_id=$1 AND project=$2 ORDER BY sequence LIMIT 20001`, scope.Owner, scope.Project)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e learning.Event
			var seq int64
			var raw []byte
			if err := rows.Scan(&seq, &raw); err != nil {
				return err
			}
			if err := json.Unmarshal(raw, &e); err != nil {
				return err
			}
			e.Sequence = seq
			result.Events = append(result.Events, e)
		}
		if err = rows.Err(); err != nil {
			return err
		}
		rows.Close()
		result.TooMany = len(result.Events) > 20000
		return tx.QueryRow(ctx, `SELECT count(*) FROM agent.learning_receipts
			WHERE session_id=$1 AND learning_project=$2 AND last_duplicate_at > $3 AND last_duplicate_at <= $4`,
			scope.Owner, scope.Project, at.Add(-24*time.Hour), at).Scan(&result.DuplicatedKeys)
	})
	return result, err
}
