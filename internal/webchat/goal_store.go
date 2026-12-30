package webchat

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Long-term goals. Title/status/target date stay plaintext metadata; the
// detail text, decomposed steps and review linkage live in the sealed
// payload like scheduled task text.
type goalRow struct {
	ID         string     `json:"id"`
	Title      string     `json:"title"`
	Status     string     `json:"status"`
	TargetDate *time.Time `json:"target_date,omitempty"`
	Created    time.Time  `json:"created_at"`
	Updated    time.Time  `json:"updated_at"`
}

type goalStep struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Due    string `json:"due,omitempty"`
	Status string `json:"status"` // pending | done | skipped
}

type goalPayload struct {
	Detail     string     `json:"detail,omitempty"`
	Steps      []goalStep `json:"steps,omitempty"`
	ReviewTask string     `json:"review_task,omitempty"`
	Note       string     `json:"note,omitempty"`
}

func goalBinding(owner int64, id string) []byte {
	return []byte(fmt.Sprintf("webchat/goal/v1/%d/%s", owner, id))
}

func (s *store) goalSeal(owner int64, id string, p goalPayload) ([]byte, error) {
	return s.sealJSON(goalBinding(owner, id), p)
}

const goalFields = "id,title,status,target_date,created_at,updated_at"

type goalWithSteps struct {
	goalRow
	Payload goalPayload
}

func (s *store) goalList(ctx context.Context, owner int64) ([]goalWithSteps, error) {
	return ownerRows(ctx, s, owner, `SELECT `+goalFields+`,payload FROM webchat.goals
		WHERE owner_id=$1 ORDER BY created_at DESC LIMIT 100`, func(row pgx.CollectableRow) (goalWithSteps, error) {
		var x goalWithSteps
		var sealed []byte
		if err := row.Scan(&x.ID, &x.Title, &x.Status, &x.TargetDate, &x.Created, &x.Updated, &sealed); err != nil {
			return x, err
		}
		// The list can still display the metadata of an unreadable goal.
		_ = s.openJSON(goalBinding(owner, x.ID), sealed, &x.Payload)
		return x, nil
	})
}

// goalGet loads one goal with its decrypted payload.
func (s *store) goalGet(ctx context.Context, owner int64, id string) (goalRow, goalPayload, error) {
	var x goalRow
	var sealed []byte
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT "+goalFields+",payload FROM webchat.goals WHERE owner_id=$1 AND id=$2", owner, id).
			Scan(&x.ID, &x.Title, &x.Status, &x.TargetDate, &x.Created, &x.Updated, &sealed)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return x, goalPayload{}, errMissing
	}
	if err != nil {
		return x, goalPayload{}, err
	}
	var p goalPayload
	err = s.openJSON(goalBinding(owner, id), sealed, &p)
	return x, p, err
}

func (s *store) goalCreate(ctx context.Context, owner int64, id, title string, target *time.Time, payload []byte) (goalRow, error) {
	var x goalRow
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM webchat.goals WHERE owner_id=$1 AND status NOT IN ('done','archived')", owner).Scan(&n); err != nil {
			return err
		}
		if n >= 50 {
			return errors.New("goal limit reached")
		}
		if err := ensureFollowups(ctx, tx, owner); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO webchat.goals(owner_id,id,title,status,target_date,payload)
			VALUES($1,$2,$3,'active',$4,$5) RETURNING `+goalFields,
			owner, id, title, target, payload).
			Scan(&x.ID, &x.Title, &x.Status, &x.TargetDate, &x.Created, &x.Updated)
	})
	return x, err
}

// goalSave writes status and/or payload under a status guard so concurrent
// edits cannot resurrect a finished goal.
func (s *store) goalSave(ctx context.Context, owner int64, id, status string, payload []byte, allowStatuses ...string) (goalRow, error) {
	var x goalRow
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `UPDATE webchat.goals SET status=$3,payload=$4,updated_at=now()
			WHERE owner_id=$1 AND id=$2 AND ($5::text[] IS NULL OR status=ANY($5))
			RETURNING `+goalFields, owner, id, status, payload, allowStatuses).
			Scan(&x.ID, &x.Title, &x.Status, &x.TargetDate, &x.Created, &x.Updated)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return x, errConflict
	}
	return x, err
}
