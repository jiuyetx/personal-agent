// Package postgres implements chat.Store using a dedicated PostgreSQL schema.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"personal-agent/internal/chat"
	"personal-agent/internal/memory"
	"personal-agent/internal/semantic"
)

type Store struct {
	Embed  semantic.Client
	pool   *pgxpool.Pool
	tunnel *tunnel
}

func (s *Store) Close() {
	s.pool.Close()
	if s.tunnel != nil {
		s.tunnel.close()
	}
}

// One statement reads revision and history from the same snapshot.
func (s *Store) Load(ctx context.Context, id string) (chat.Snapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT s.revision, t.question, t.answer
 FROM agent.sessions s LEFT JOIN LATERAL (
   SELECT revision,question,answer FROM agent.turns
   WHERE session_id=s.id AND revision>s.reset_at_revision
   ORDER BY revision DESC LIMIT $2
 ) t ON true WHERE s.id=$1 ORDER BY t.revision`, id, chat.MaxTurns)
	if err != nil {
		return chat.Snapshot{}, fmt.Errorf("读取会话：%w", err)
	}
	defer rows.Close()
	var snap chat.Snapshot
	for rows.Next() {
		var q, a *string
		if err := rows.Scan(&snap.Revision, &q, &a); err != nil {
			return chat.Snapshot{}, err
		}
		if q != nil && a != nil {
			snap.History = append(snap.History, chat.Turn{Question: *q, Answer: *a})
		}
	}
	return snap, rows.Err()
}

// Commit advances the revision and stores one complete turn atomically.
// A nil turn marks a reset. Previous rows are retained but no longer loaded.
func (s *Store) Commit(ctx context.Context, id string, rev int64, turn *chat.Turn) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if rev == 0 {
			if _, err := tx.Exec(ctx, `INSERT INTO agent.sessions(id) VALUES($1) ON CONFLICT DO NOTHING`, id); err != nil {
				return err
			}
		}
		var next int64
		err := tx.QueryRow(ctx, `UPDATE agent.sessions SET revision=revision+1,
    reset_at_revision=CASE WHEN $3 THEN revision+1 ELSE reset_at_revision END,
    updated_at=now() WHERE id=$1 AND revision=$2 RETURNING revision`, id, rev, turn == nil).Scan(&next)
		if errors.Is(err, pgx.ErrNoRows) {
			return chat.ErrConflict
		}
		if err != nil {
			return err
		}
		if turn == nil {
			_, err = tx.Exec(ctx, "DELETE FROM agent.conversation_summaries WHERE session_id=$1", id)
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO agent.turns(session_id,revision,question,answer) VALUES($1,$2,$3,$4)`,
			id, next, turn.Question, turn.Answer)
		if err != nil {
			return err
		}
		if _, ok := memory.Extract(turn.Question, turn.Project); ok {
			_, err = tx.Exec(ctx, "INSERT INTO agent.memory_jobs(session_id,revision,project) VALUES($1,$2,$3)", id, next, turn.Project)
		}
		return err
	})
}
