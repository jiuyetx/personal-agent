package postgres

import (
	"context"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/episode"
)

// EpisodeTurns uses the existing turn log. A single snapshot includes both
// the reset fence and the revision used to conditionally commit a continuation.
func (s *Store) EpisodeTurns(ctx context.Context, id string, q episode.Query, target int64) ([]chat.RecordedTurn, int64, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var from, until *time.Time
	if !q.From.IsZero() {
		from, until = &q.From, &q.Until
	}
	rows, err := s.pool.Query(ctx, `
        SELECT s.revision,t.revision,t.created_at,t.question,t.answer
        FROM agent.sessions s JOIN agent.turns t ON t.session_id=s.id
        WHERE s.id=$1 AND t.revision>s.reset_at_revision
          AND ($2::bigint=0 OR t.revision=$2)
          AND ($3::timestamptz IS NULL OR t.created_at >= $3 AND t.created_at < $4)
          AND NOT EXISTS (SELECT FROM unnest($5::text[]) AS term
                          WHERE strpos(lower(t.question || ' ' || t.answer),lower(term))=0)
        ORDER BY t.revision DESC LIMIT 50`, id, target, from, until, q.Words)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var result []chat.RecordedTurn
	var rev int64
	for rows.Next() {
		var t chat.RecordedTurn
		if err = rows.Scan(&rev, &t.Revision, &t.At, &t.Question, &t.Answer); err != nil {
			return nil, 0, err
		}
		result = append(result, t)
	}
	return result, rev, rows.Err()
}
