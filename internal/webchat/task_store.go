package webchat

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"personal-agent/internal/policy"
)

const taskFields = "id,tool,conversation_id,revision,status,attempts,created_at,expires_at,trace_id"

func scanTask(row pgx.Row, x *task, extra ...any) error {
	fields := []any{&x.ID, &x.Tool, &x.Conversation, &x.Revision, &x.Status, &x.Attempts, &x.Created, &x.Expires, &x.TraceID}
	err := row.Scan(append(fields, extra...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return errMissing
	}
	if err == nil && (x.Status == "pending" || x.Status == "failed") && !time.Now().Before(x.Expires) {
		x.Status = "expired"
	}
	return err
}

func (s *store) listTasks(ctx context.Context, owner int64) (taskList, error) {
	out := taskList{map[string]bool{exportTool: false, checklistTool: false}, []task{}}
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "SELECT tool,enabled FROM webchat.grants WHERE owner_id=$1", owner)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			var enabled bool
			if err = rows.Scan(&name, &enabled); err != nil {
				return err
			}
			out.Grants[name] = enabled
		}
		if rows.Err() != nil {
			return rows.Err()
		}
		tasks, err := tx.Query(ctx, "SELECT "+taskFields+" FROM webchat.tasks WHERE owner_id=$1 ORDER BY created_at DESC LIMIT 100", owner)
		if err != nil {
			return err
		}
		defer tasks.Close()
		for tasks.Next() {
			var x task
			if err = scanTask(tasks, &x); err != nil {
				return err
			}
			out.Tasks = append(out.Tasks, x)
		}
		return tasks.Err()
	})
	return out, err
}

func taskBinding(owner int64, x task) []byte {
	return []byte(fmt.Sprintf("webchat/task/v1/%d/%s/%s/%s/%d", owner, x.ID, x.Tool, x.Conversation, x.Revision))
}

func (s *store) taskDetail(ctx context.Context, owner int64, id string) (task, error) {
	var x task
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		var sealed []byte
		if err := scanTask(tx.QueryRow(ctx, "SELECT "+taskFields+",result FROM webchat.tasks WHERE owner_id=$1 AND id=$2", owner, id), &x, &sealed); err != nil {
			return err
		}
		if x.Status == "completed" {
			data, err := s.aead.Open(nil, nil, sealed, taskBinding(owner, x))
			if err != nil {
				return err
			}
			x.Result = string(data)
		}
		return nil
	})
	return x, err
}

func (s *store) deleteTask(ctx context.Context, owner int64, id string) error {
	return s.deleteOwned(ctx, owner, id, "DELETE FROM webchat.tasks WHERE owner_id=$1 AND id=$2")
}

func (s *store) setGrant(ctx context.Context, owner int64, tool string, enabled bool) error {
	return s.scoped(ctx, owner, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO webchat.grants(owner_id,tool,enabled) VALUES($1,$2,$3)
       ON CONFLICT(owner_id,tool) DO UPDATE SET enabled=EXCLUDED.enabled`, owner, tool, enabled)
		if err == nil && !enabled {
			_, err = tx.Exec(ctx, `UPDATE webchat.tasks SET status='cancelled'
          WHERE owner_id=$1 AND tool=$2 AND status IN ('pending','failed')`, owner, tool)
		}
		return err
	})
}

// Acquire the grant before the task, serializing revocation with approval.
// The owner is derived exclusively from the authenticated, page-bound session.
func grantMode(ctx context.Context, tx pgx.Tx, owner int64, tool string) (policy.Mode, error) {
	var on bool
	err := tx.QueryRow(ctx, `SELECT enabled FROM webchat.grants WHERE owner_id=$1 AND tool=$2 FOR UPDATE`, owner, tool).Scan(&on)
	if errors.Is(err, pgx.ErrNoRows) {
		return policy.Off, nil
	}
	if err != nil || !on {
		return policy.Off, err
	}
	return policy.Ask, nil
}

func sameRevision(ctx context.Context, tx pgx.Tx, owner int64, id string, revision int64) error {
	var current int64
	err := tx.QueryRow(ctx, "SELECT revision FROM webchat.conversations WHERE owner_id=$1 AND id=$2 FOR SHARE", owner, id).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return errMissing
	}
	if err == nil && current != revision {
		return errConflict
	}
	return err
}

func (s *store) createTask(ctx context.Context, t *trace, owner int64, q taskRequest) (task, error) {
	var x task
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		mode, err := grantMode(ctx, tx, owner, q.Tool)
		if err != nil {
			return err
		}
		if t.decide(ctx, owner, q.Tool, mode, false) != policy.RequireApproval {
			return errDenied
		}
		if err = sameRevision(ctx, tx, owner, q.Conversation, q.Revision); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE webchat.tasks SET status='expired'
         WHERE owner_id=$1 AND tool=$2 AND status IN ('pending','failed') AND expires_at<=clock_timestamp()`, owner, q.Tool); err != nil {
			return err
		}
		// A double click or lost response returns the same outstanding request.
		row := tx.QueryRow(ctx, `INSERT INTO webchat.tasks(owner_id,id,tool,conversation_id,revision,status,trace_id)
        VALUES($1,$2,$3,$4,$5,'pending',$6)
        ON CONFLICT(owner_id,tool,conversation_id,revision) WHERE status='pending' DO UPDATE SET status='pending'
        RETURNING `+taskFields, owner, randomID(), q.Tool, q.Conversation, q.Revision, t.ID)
		if err = scanTask(row, &x); err != nil {
			return err
		}
		// Bound retained copies in addition to supporting explicit erasure.
		_, err = tx.Exec(ctx, `DELETE FROM webchat.tasks WHERE owner_id=$1 AND tool=$2 AND id IN
       (SELECT id FROM webchat.tasks WHERE owner_id=$1 AND tool=$2 ORDER BY created_at DESC OFFSET 50)`, owner, q.Tool)
		return err
	})
	if err == nil {
		t.TaskStatus = x.Status
	}
	return x, err
}

func (s *store) act(ctx context.Context, t *trace, owner int64, id string, q taskAction) (task, error) {
	var x task
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		var tool string
		err := tx.QueryRow(ctx, "SELECT tool FROM webchat.tasks WHERE owner_id=$1 AND id=$2", owner, id).Scan(&tool)
		if errors.Is(err, pgx.ErrNoRows) {
			return errMissing
		}
		if err != nil {
			return err
		}
		mode, err := grantMode(ctx, tx, owner, tool)
		if err != nil {
			return err
		}
		if err = scanTask(tx.QueryRow(ctx, "SELECT "+taskFields+" FROM webchat.tasks WHERE owner_id=$1 AND id=$2 FOR UPDATE", owner, id), &x); err != nil {
			return err
		}
		if *q.Attempts != x.Attempts || x.Tool != tool {
			return errConflict
		}
		var sealed []byte
		switch {
		case q.Action == "reject" && x.Status == "pending":
			x.Status = "rejected"
		case q.Action == "cancel" && (x.Status == "pending" || x.Status == "failed"):
			x.Status = "cancelled"
		case q.Action == "approve" && x.Status == "pending", q.Action == "retry" && x.Status == "failed" && x.Attempts < 3:
			if err = sameRevision(ctx, tx, owner, x.Conversation, x.Revision); errors.Is(err, errConflict) {
				x.Status = "stale"
				break
			} else if err != nil {
				return err
			}
			if !time.Now().Before(x.Expires) {
				return errConflict
			}
			if t.decide(ctx, owner, x.Tool, mode, true) != policy.Allow {
				return errDenied
			}
			x.Attempts++
			turns, err := s.historyTx(ctx, tx, owner, x.Conversation, 0)
			if err != nil {
				return err
			}
			output, ok := executeTask(ctx, t, owner, x, turns)
			if ok {
				x.Status = "completed"
				sealed = s.aead.Seal(nil, nil, []byte(output), taskBinding(owner, x))
			} else {
				x.Status = "failed"
			}
		default:
			return errConflict
		}
		x.TraceID = t.ID
		_, err = tx.Exec(ctx, `UPDATE webchat.tasks SET status=$3,attempts=$4,trace_id=$5,result=$6 WHERE owner_id=$1 AND id=$2`, owner, id, x.Status, x.Attempts, t.ID, sealed)
		if err != nil || (x.Status != "completed" && x.Status != "failed") {
			return err
		}
		return s.workReceipt(ctx, tx, owner, fmt.Sprintf("%s/%d", id, x.Attempts), taskOutcome(x))
	})
	if err == nil {
		t.TaskStatus = x.Status
	}
	return x, err
}
