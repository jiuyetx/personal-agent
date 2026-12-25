package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

func (s *Store) LoadWechat(ctx context.Context, id string) ([]byte, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, "SELECT data FROM agent.wechat_state WHERE session_id=$1", id).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return raw, err
}
func (s *Store) SaveWechat(id string, raw []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	_, e := s.pool.Exec(ctx, "INSERT INTO agent.wechat_state(session_id,data) VALUES($1,$2) ON CONFLICT(session_id) DO UPDATE SET data=excluded.data, updated_at=now()", id, raw)
	return e
}
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// ApplyWechatTool shares the inbound receipt namespace without counting a
// reminder or permission change as a learning event.
func (s *Store) ApplyWechatTool(ctx context.Context, session, key string, apply func([]byte) ([]byte, error)) ([]byte, error) {
	return s.applyWechatMessage(ctx, session, key, nil, func(_ context.Context, _ pgx.Tx, raw []byte) ([]byte, error) { return apply(raw) })
}

// RecordWechatRedelivery updates only existing audit rows. The message may
// belong to a different project than the one currently selected.
func (s *Store) RecordWechatRedelivery(ctx context.Context, session, key string, at time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	_, err := s.pool.Exec(ctx, `WITH receipt AS (
		UPDATE agent.learning_receipts
		SET duplicate_count=duplicate_count+1,last_duplicate_at=greatest(last_duplicate_at,$3::timestamptz)
		WHERE session_id=$1 AND message_key=$2 AND learning_project IS NOT NULL
	)
	UPDATE agent.learning_tool_audit SET duplicates=duplicates+1
	WHERE session_id=$1 AND request_id=$2`, session, key, at)
	return err
}
