package postgres

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"time"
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
