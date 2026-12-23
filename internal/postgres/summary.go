package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"personal-agent/internal/chat"
)

func (s *Store) SummaryWindow(ctx context.Context, id string, rev int64) (chat.SummaryWindow, error) {
	var w chat.SummaryWindow
	rows, err := s.pool.Query(ctx, `SELECT a.reset_at_revision,
 coalesce(b.through_revision,a.reset_at_revision),coalesce(b.content,''),t.revision,t.question,t.answer
 FROM agent.sessions a
 LEFT JOIN agent.conversation_summaries b ON b.session_id=a.id AND b.reset_revision=a.reset_at_revision
 LEFT JOIN LATERAL (
  SELECT revision,question,answer FROM agent.turns
  WHERE session_id=a.id AND revision>coalesce(b.through_revision,a.reset_at_revision)
  AND revision<=a.revision-$3 ORDER BY revision LIMIT 8
 ) t ON true WHERE a.id=$1 AND a.revision=$2 ORDER BY t.revision`, id, rev, chat.MaxTurns)
	if err != nil {
		return w, err
	}
	defer rows.Close()
	for rows.Next() {
		var r *int64
		var q, a *string
		if err = rows.Scan(&w.Reset, &w.Previous, &w.Text, &r, &q, &a); err != nil {
			return w, err
		}
		if r != nil {
			w.Through = *r
			w.Older = append(w.Older, chat.Turn{Question: *q, Answer: *a})
		}
	}
	return w, rows.Err()
}

func (s *Store) SaveSummary(ctx context.Context, id string, w chat.SummaryWindow, content string) (bool, error) {
	var saved bool
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var reset, revision int64
		err := tx.QueryRow(ctx, "SELECT reset_at_revision,revision FROM agent.sessions WHERE id=$1 FOR UPDATE", id).Scan(&reset, &revision)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if reset != w.Reset || w.Through <= reset || w.Through > revision-chat.MaxTurns {
			return nil
		}
		tag, err := tx.Exec(ctx, `INSERT INTO agent.conversation_summaries(session_id,reset_revision,through_revision,content)
  VALUES($1,$2,$3,$4) ON CONFLICT(session_id) DO UPDATE SET reset_revision=excluded.reset_revision,
  through_revision=excluded.through_revision,content=excluded.content
  WHERE agent.conversation_summaries.reset_revision=$2 AND agent.conversation_summaries.through_revision=$5`,
			id, w.Reset, w.Through, content, w.Previous)
		saved = tag.RowsAffected() == 1
		return err
	})
	return saved, err
}
