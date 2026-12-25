package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// AdvanceWorkflow serializes autonomous transitions with inbound commands.
// Unlike inbound messages, polls do not need a permanent receipt per tick.
// The callback verifies the persisted lease and must perform no external I/O.
func (s *Store) AdvanceWorkflow(ctx context.Context, session string, transition func([]byte) ([]byte, error)) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	var next []byte
	err := s.learningTransaction(ctx, func(tx pgx.Tx) error {
		raw, err := lockWechatState(ctx, tx, session)
		if err != nil {
			return err
		}
		next, err = transition(raw)
		if err != nil {
			return err
		}
		if next == nil {
			next = raw
			return nil
		}
		_, err = tx.Exec(ctx, "UPDATE agent.wechat_state SET data=$2, updated_at=now() WHERE session_id=$1", session, next)
		return err
	})
	return next, err
}
