package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"personal-agent/internal/learning"
)

// Only retry server-confirmed transaction aborts. Timeouts and connection
// loss can leave the outcome unknown and must use the normal receipt path.
// The callback can run more than once. Keep all effects inside this transaction.
func (s *Store) learningTransaction(ctx context.Context, apply func(pgx.Tx) error) error {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := pgx.BeginFunc(ctx, s.pool, apply)
		var cause *pgconn.PgError
		if attempt >= 2 || !errors.As(err, &cause) || (cause.Code != "40001" && cause.Code != "40P01") {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After((10 * time.Millisecond) << attempt):
		}
	}
}

// InitWechatLearning seeds the stream once, under the same lock used by
// learning commands. The seed state is used only when PostgreSQL has no state.
func (s *Store) InitWechatLearning(ctx context.Context, session string, seed []byte, snapshots func([]byte, time.Time) ([]learning.Event, error)) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var raw []byte
	err := s.learningTransaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO agent.wechat_state(session_id,data) VALUES($1,$2) ON CONFLICT DO NOTHING", session, seed); err != nil {
			return err
		}
		var err error
		raw, err = lockWechatState(ctx, tx, session)
		if err != nil {
			return err
		}
		captured := time.Now().UTC()
		tag, err := tx.Exec(ctx, "INSERT INTO agent.learning_streams VALUES($1,$2) ON CONFLICT DO NOTHING", session, captured)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		baseline, err := snapshots(raw, captured)
		if err != nil {
			return err
		}
		return appendLearningEvents(ctx, tx, session, "snapshot", baseline)
	})
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// ApplyWechatLearning commits the message receipt, events, and current state
// with its queued reply. The callback may only compute changes to that state.
func (s *Store) ApplyWechatLearning(ctx context.Context, session, key string, received time.Time, apply func([]byte) ([]byte, []learning.Event, error)) ([]byte, error) {
	return s.applyWechatMessage(ctx, session, key, &received, func(ctx context.Context, tx pgx.Tx, raw []byte) ([]byte, error) {
		next, events, err := apply(raw)
		if err != nil {
			return nil, err
		}
		if err = appendLearningEvents(ctx, tx, session, key, events); err != nil {
			return nil, err
		}
		return next, nil
	})
}

// The receipt and pending reply share the transaction with all changes made
// by the callback. Redelivery returns the saved state without rerunning it.
func (s *Store) applyWechatMessage(ctx context.Context, session, key string, learningReceived *time.Time, apply func(context.Context, pgx.Tx, []byte) ([]byte, error)) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var raw []byte
	err := s.learningTransaction(ctx, func(tx pgx.Tx) error {
		var err error
		raw, err = lockWechatState(ctx, tx, session)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO agent.learning_receipts(session_id,message_key,learning_project)
			VALUES($1,$2,CASE WHEN $3 THEN coalesce($4::jsonb->>'Project','') ELSE NULL END)
			ON CONFLICT DO NOTHING`, session, key, learningReceived != nil, raw)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			if learningReceived == nil {
				return nil
			}
			_, err = tx.Exec(ctx, `UPDATE agent.learning_receipts
			   SET duplicate_count=duplicate_count+1,last_duplicate_at=greatest(last_duplicate_at,$3::timestamptz)
			   WHERE session_id=$1 AND message_key=$2 AND learning_project IS NOT NULL`, session, key, *learningReceived)
			return err
		}
		next, err := apply(ctx, tx, raw)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "UPDATE agent.wechat_state SET data=$2, updated_at=now() WHERE session_id=$1", session, next); err != nil {
			return err
		}
		raw = next
		return nil
	})
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func lockWechatState(ctx context.Context, tx pgx.Tx, session string) ([]byte, error) {
	var raw []byte
	err := tx.QueryRow(ctx, "SELECT data FROM agent.wechat_state WHERE session_id=$1 FOR UPDATE", session).Scan(&raw)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func appendLearningEvents(ctx context.Context, tx pgx.Tx, session, key string, events []learning.Event) error {
	for i, e := range events {
		e.Owner, e.ID = session, fmt.Sprintf("%s/%d", key, i+1)
		var plan, step any
		switch e.Kind {
		case learning.Confirmed, learning.Imported:
			plan, step = e.Step.PlanID, e.Step.Step
		case learning.Carried:
			if e.Next == nil {
				return fmt.Errorf("顺延事件缺少新步骤")
			}
			plan, step = e.Next.PlanID, e.Next.Step
		}
		switch e.Kind {
		case learning.Carried, learning.Completed, learning.Undone:
			var data []byte
			if err := tx.QueryRow(ctx, `SELECT data FROM agent.learning_events
				WHERE session_id=$1 AND project=$2 AND arrival_plan=$3 AND arrival_step=$4`,
				session, e.Project, e.Step.PlanID, e.Step.Step).Scan(&data); err != nil {
				return fmt.Errorf("查找学习步骤来源：%w", err)
			}
			var origin learning.Event
			if err := json.Unmarshal(data, &origin); err != nil {
				return err
			}
			e.Root = origin.Root
		}
		data, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO agent.learning_events
			(session_id, project, event_id, arrival_plan, arrival_step, data) VALUES($1,$2,$3,$4,$5,$6)`,
			session, e.Project, e.ID, plan, step, data); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) LearningReport(ctx context.Context, scope learning.Scope, week, asOf time.Time) (learning.Report, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	var captured time.Time
	err := s.pool.QueryRow(ctx, "SELECT captured_at FROM agent.learning_streams WHERE session_id=$1", scope.Owner).Scan(&captured)
	if errors.Is(err, pgx.ErrNoRows) {
		return learning.WeeklyReport(nil, scope, week, asOf)
	}
	if err != nil {
		return learning.Report{}, err
	}
	rows, err := s.pool.Query(ctx, `SELECT sequence,data FROM agent.learning_report_events
		WHERE session_id=$1 AND project=$2 ORDER BY sequence`, scope.Owner, scope.Project)
	if err != nil {
		return learning.Report{}, err
	}
	defer rows.Close()
	var events []learning.Event
	for rows.Next() {
		var sequence int64
		var data []byte
		if err := rows.Scan(&sequence, &data); err != nil {
			return learning.Report{}, err
		}
		var e learning.Event
		if err := json.Unmarshal(data, &e); err != nil {
			return learning.Report{}, err
		}
		e.Sequence = sequence
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return learning.Report{}, err
	}
	report, err := learning.WeeklyReport(events, scope, week, asOf)
	report.CapturedAt = captured
	return report, err
}
