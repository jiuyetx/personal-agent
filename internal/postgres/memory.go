package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"personal-agent/internal/memory"
)

const fields = `id,kind,scope,topic,content,status,source,expires_at`

func scanMemory(r pgx.Row) (m memory.Item, err error) {
	err = r.Scan(&m.ID, &m.Kind, &m.Scope, &m.Topic, &m.Value, &m.Status, &m.Source, &m.Expires)
	return
}

func (s *Store) List(ctx context.Context) ([]memory.Item, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT `+fields+` FROM agent.memories WHERE status IN ('active','pending')
 AND (expires_at IS NULL OR expires_at>now()) ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []memory.Item
	for rows.Next() {
		i, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, i)
	}
	return items, rows.Err()
}

// Serialize only short, single-user memory mutations across CLI processes.
// No file IO or model calls inside this transaction.
func (s *Store) change(ctx context.Context, fn func(context.Context, pgx.Tx) error) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(72102381)"); err != nil {
			return err
		}
		return fn(ctx, tx)
	})
}

func upsert(ctx context.Context, tx pgx.Tx, m memory.Item) (memory.Item, error) {
	if err := m.Validate(); err != nil {
		return memory.Item{}, err
	}
	current, err := scanMemory(tx.QueryRow(ctx, `SELECT `+fields+` FROM agent.memories
 WHERE scope=$1 AND kind=$2 AND topic=$3 AND status='active' AND (expires_at IS NULL OR expires_at>now())`, m.Scope, m.Kind, m.Topic))
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return memory.Item{}, err
	}
	if current.ID != 0 {
		same := strings.EqualFold(strings.Join(strings.Fields(current.Value), " "), strings.Join(strings.Fields(m.Value), " "))
		if same && (m.Source != "手动" || m.Expires == nil && current.Expires == nil) {
			return current, nil
		}
		// Natural language cannot overwrite an existing preference without review.
		if m.Source != "手动" {
			m.Status = "pending"
		}
	}
	if m.Status == "pending" {
		old, err := scanMemory(tx.QueryRow(ctx, `SELECT `+fields+` FROM agent.memories WHERE scope=$1 AND kind=$2 AND topic=$3 AND status='pending'`, m.Scope, m.Kind, m.Topic))
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return memory.Item{}, err
		}
		if old.ID != 0 && old.Value == m.Value {
			return old, nil
		}
	}
	_, err = tx.Exec(ctx, `UPDATE agent.memories SET status='replaced' WHERE scope=$1 AND kind=$2 AND topic=$3
 AND (status='pending' OR (status='active' AND $4))`, m.Scope, m.Kind, m.Topic, m.Status == "active")
	if err != nil {
		return memory.Item{}, err
	}
	return scanMemory(tx.QueryRow(ctx, `INSERT INTO agent.memories(kind,scope,topic,content,status,source,expires_at)
 VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING `+fields, m.Kind, m.Scope, m.Topic, m.Value, m.Status, m.Source, m.Expires))
}

func (s *Store) Save(ctx context.Context, item memory.Item) (memory.Item, error) {
	item = s.guard(ctx, item)
	var result memory.Item
	err := s.change(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = upsert(ctx, tx, item)
		return err
	})
	return result, err
}

func (s *Store) Review(ctx context.Context, id int64, confirm bool) error {
	return s.change(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if confirm {
			item, err := scanMemory(tx.QueryRow(ctx, `SELECT `+fields+` FROM agent.memories WHERE id=$1 AND status='pending' AND (expires_at IS NULL OR expires_at>now())`, id))
			if errors.Is(err, pgx.ErrNoRows) {
				return errors.New("未找到该待确认记忆")
			}
			if err != nil {
				return err
			}
			if err = item.Validate(); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, `UPDATE agent.memories SET status='replaced' WHERE scope=$1 AND kind=$2 AND topic=$3 AND status='active'`, item.Scope, item.Kind, item.Topic); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `UPDATE agent.memories SET status='active' WHERE id=$1`, id)
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE agent.memories SET status='forgotten',content='',topic='已停用' WHERE id=$1 AND status IN ('active','pending')`, id)
		if err == nil && tag.RowsAffected() == 0 {
			return errors.New("未找到该有效或待确认记忆")
		}
		return err
	})
}

// Import receipts survive forgetting, so replaying an unchanged inbox cannot resurrect a memory.
func (s *Store) Import(ctx context.Context, items []memory.Item) (int, error) {
	count := 0
	if len(items) == 0 {
		return 0, nil
	}
	err := s.change(ctx, func(ctx context.Context, tx pgx.Tx) error {
		for _, item := range items {
			tag, err := tx.Exec(ctx, "INSERT INTO agent.memory_imports(fingerprint) VALUES($1) ON CONFLICT DO NOTHING", memory.Fingerprint(item))
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				continue
			}
			if _, err = upsert(ctx, tx, item); err != nil {
				return err
			}
			count++
		}
		return nil
	})
	return count, err
}

// Score without holding the writer lock. Under the lock, atomically claim
// the unprocessed job and upsert its candidate. A rollback releases the claim.
func (s *Store) Drain(ctx context.Context) error {
	for {
		var job int64
		var project, question string
		e := s.pool.QueryRow(ctx, `SELECT j.id,j.project,t.question FROM agent.memory_jobs j JOIN agent.turns t USING(session_id,revision)
 WHERE processed_at IS NULL ORDER BY j.id LIMIT 1`).Scan(&job, &project, &question)
		if errors.Is(e, pgx.ErrNoRows) {
			return nil
		}
		if e != nil {
			return e
		}
		item, ok := memory.Extract(question, project)
		if ok {
			item.Source = fmt.Sprintf("对话 #%d", job)
			item = s.guard(ctx, item)
		}
		e = s.change(ctx, func(ctx context.Context, tx pgx.Tx) error {
			tag, e := tx.Exec(ctx, "UPDATE agent.memory_jobs SET processed_at=now() WHERE id=$1 AND processed_at IS NULL", job)
			if e != nil || tag.RowsAffected() == 0 || !ok {
				return e
			}
			_, e = upsert(ctx, tx, item)
			return e
		})
		if e != nil {
			return e
		}
	}
}
