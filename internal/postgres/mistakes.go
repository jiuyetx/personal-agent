package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"personal-agent/internal/learning"
	"personal-agent/internal/screenshot"
)

type MistakeRecord struct {
	screenshot.Fields
	ID         string
	Revision   int
	ApprovedAt time.Time
}

type MistakeRepository struct{ tx pgx.Tx }

func (s *Store) ApplyWechatMistake(ctx context.Context, owner, key string, apply func(context.Context, []byte, MistakeRepository) ([]byte, error)) ([]byte, error) {
	return s.applyWechatMessage(ctx, owner, key, nil, func(ctx context.Context, tx pgx.Tx, raw []byte) ([]byte, error) {
		return apply(ctx, raw, MistakeRepository{tx: tx})
	})
}

func (r MistakeRepository) Find(ctx context.Context, s learning.Scope, id string) (MistakeRecord, bool, error) {
	m := MistakeRecord{ID: id}
	err := r.tx.QueryRow(ctx, `SELECT revision,topic,question,answer,approved_at
		FROM agent.learning_mistakes WHERE session_id=$1 AND project=$2 AND id=$3`, s.Owner, s.Project, id).
		Scan(&m.Revision, &m.Topic, &m.Question, &m.Answer, &m.ApprovedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, false, nil
	}
	return m, err == nil, err
}

func (r MistakeRepository) Save(ctx context.Context, s learning.Scope, m MistakeRecord) error {
	_, err := r.tx.Exec(ctx, `INSERT INTO agent.learning_mistakes(session_id,project,id,revision,topic,question,answer,approved_at)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, s.Owner, s.Project, m.ID, m.Revision, m.Topic, m.Question, m.Answer, m.ApprovedAt)
	return err
}
