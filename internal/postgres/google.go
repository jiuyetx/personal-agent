package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"personal-agent/internal/google"
)

func (s *Store) GoogleLoad(ctx context.Context, owner string) ([]byte, int64, error) {
	var data []byte
	var rev int64
	err := s.pool.QueryRow(ctx, "SELECT payload,revision FROM agent.google_accounts WHERE owner_id=$1", owner).Scan(&data, &rev)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, nil
	}
	return data, rev, err
}

// A stale worker must never revive a revoked grant or consume a ticket twice.
func (s *Store) GoogleSave(ctx context.Context, owner string, rev int64, data []byte) error {
	sql := "UPDATE agent.google_accounts SET payload=$3, revision=revision+1 WHERE owner_id=$1 AND revision=$2"
	if rev == 0 {
		sql = "INSERT INTO agent.google_accounts(owner_id,revision,payload) VALUES ($1,$2::bigint+1,$3) ON CONFLICT DO NOTHING"
	}
	result, err := s.pool.Exec(ctx, sql, owner, rev, data)
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return errors.New("google state changed")
	}
	return nil
}

// GoogleTransition commits the encrypted state and its event at the same revision.
func (s *Store) GoogleTransition(ctx context.Context, owner string, rev int64, data []byte, event google.Event) error {
	return s.learningTransaction(ctx, func(tx pgx.Tx) error {
		started := time.Now()
		tag, err := tx.Exec(ctx, "UPDATE agent.google_accounts SET payload=$3, revision=revision+1 WHERE owner_id=$1 AND revision=$2", owner, rev, data)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return google.ErrStaleRevision
		}
		if event.Stage == "commit" {
			event.ElapsedMS = time.Since(started).Milliseconds()
		}
		_, err = tx.Exec(ctx, `INSERT INTO agent.google_workflow_events
   (owner_id,workflow_id,revision,stage,outcome,phase,elapsed_ms)
   VALUES($1,$2,$3,$4,$5,$6,$7)`, owner, event.ID, rev+1, event.Stage, event.Outcome, string(event.Phase), event.ElapsedMS)
		return err
	})
}

func (s *Store) GoogleAudit(ctx context.Context, owner, id, stage, result string, ms int64) error {
	_, err := s.pool.Exec(ctx, `WITH expired AS (DELETE FROM agent.google_audit WHERE owner_id=$1 AND recorded_at < now()-interval '7 days')
 INSERT INTO agent.google_audit(owner_id,trace_id,stage,outcome,elapsed_ms) VALUES($1,$2,$3,$4,$5)`, owner, id, stage, result, ms)
	return err
}

// GoogleTrace reads only fixed stage names, durations and result codes.
func (s *Store) GoogleTrace(ctx context.Context, owner string) (string, error) {
	rows, err := s.pool.Query(ctx, `SELECT trace_id,stage,outcome,elapsed_ms FROM agent.google_audit
 WHERE owner_id=$1 AND trace_id=(
  SELECT trace_id FROM agent.google_audit WHERE owner_id=$1 AND recorded_at>now()-interval '7 days'
   AND stage NOT IN ('google.trace','sync') ORDER BY recorded_at DESC LIMIT 1)
 ORDER BY recorded_at LIMIT 40`, owner)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var out strings.Builder
	for rows.Next() {
		var trace, stage, result string
		var elapsed int64
		if err := rows.Scan(&trace, &stage, &result, &elapsed); err != nil {
			return "", err
		}
		if out.Len() == 0 {
			fmt.Fprintf(&out, "Google Trace %s\n", trace)
		}
		fmt.Fprintf(&out, "%s · %s · %d ms\n", stage, result, elapsed)
	}
	if out.Len() == 0 {
		return "尚无 Google 记录。", rows.Err()
	}
	return out.String(), rows.Err()
}
