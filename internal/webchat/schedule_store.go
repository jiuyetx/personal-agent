package webchat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// schedRow mirrors one webchat.scheduled record. Payload stays sealed until
// scheduledGet opens it for the owning scope.
type schedRow struct {
	ID              string     `json:"id"`
	Kind            string     `json:"kind"`
	Spec            string     `json:"spec"`
	Conv            string     `json:"conversation_id"`
	NextRunAt       time.Time  `json:"next_run_at"`
	LastRunAt       *time.Time `json:"last_run_at,omitempty"`
	Runs            int        `json:"runs"`
	Status          string     `json:"status"`
	Created         time.Time  `json:"created_at"`
	InterestChecked *time.Time `json:"interest_checked_at,omitempty"`
	InterestProblem bool       `json:"interest_problem,omitempty"`
}

type schedClaim struct {
	Owner int64
	ID    string
}

const schedFields = "id,kind,spec,conversation_id,next_run_at,last_run_at,runs,status,created_at,interest_checked_at,interest_problem"

func scanSched(row pgx.Row, x *schedRow, extra ...any) error {
	fields := []any{&x.ID, &x.Kind, &x.Spec, &x.Conv, &x.NextRunAt, &x.LastRunAt, &x.Runs, &x.Status, &x.Created, &x.InterestChecked, &x.InterestProblem}
	return row.Scan(append(fields, extra...)...)
}

// claimScheduled leases a bounded batch of due tasks across owners through
// the security-definer function. It returns identifiers only.
func (s *store) claimScheduled(ctx context.Context, limit int) ([]schedClaim, error) {
	rows, err := s.db.Query(ctx, "SELECT owner_id,id FROM webchat.claim_scheduled($1)", limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[schedClaim])
}

func (s *store) claimInterestScheduled(ctx context.Context, limit int) ([]schedClaim, error) {
	rows, err := s.db.Query(ctx, "SELECT owner_id,id FROM webchat.claim_interest_scheduled($1)", limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[schedClaim])
}

func schedBinding(owner int64, id string) []byte {
	return []byte(fmt.Sprintf("webchat/schedule/v1/%d/%s", owner, id))
}

type schedPayload struct {
	Text     string         `json:"text"`
	Mail     []briefMailbox `json:"mail,omitempty"`
	Interest *interestGrant `json:"interest,omitempty"`
}

// scheduledGet reads one task inside the owner's scope and opens its payload.
func (s *store) scheduledGet(ctx context.Context, owner int64, id string) (schedRow, []byte, error) {
	var x schedRow
	var sealed []byte
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		return scanSched(tx.QueryRow(ctx, "SELECT "+schedFields+",payload FROM webchat.scheduled WHERE owner_id=$1 AND id=$2", owner, id), &x, &sealed)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return x, nil, errMissing
	}
	if err != nil {
		return x, nil, err
	}
	plain, err := s.aead.Open(nil, nil, sealed, schedBinding(owner, id))
	if err != nil {
		return x, nil, err
	}
	return x, plain, nil
}

type scheduledItem struct {
	schedRow
	Text    string
	Reasons map[string]int
}

// Read the sealed text with its metadata in one consistent owner-scoped query.
func (s *store) scheduledList(ctx context.Context, owner int64, limit int) ([]scheduledItem, error) {
	return ownerRows(ctx, s, owner, `SELECT `+schedFields+`,payload,interest_progress FROM webchat.scheduled
		WHERE owner_id=$1 ORDER BY created_at DESC LIMIT $2`, func(row pgx.CollectableRow) (scheduledItem, error) {
		var item scheduledItem
		var sealed, interestState []byte
		if err := scanSched(row, &item.schedRow, &sealed, &interestState); err != nil {
			return item, err
		}
		var payload schedPayload
		if s.openJSON(schedBinding(owner, item.ID), sealed, &payload) == nil {
			item.Text = payload.Text
		}
		if item.Kind == interestBriefKind && interestState != nil {
			var progress interestProgress
			if s.openJSON(interestProgressBinding(owner, item.ID), interestState, &progress) == nil {
				item.Reasons = progress.Reasons
			}
		}
		return item, nil
	}, limit)
}

func (s *store) scheduledCreate(ctx context.Context, owner int64, kind, spec, conv, text string, next time.Time) (schedRow, error) {
	return s.createScheduledPayload(ctx, owner, kind, spec, conv, schedPayload{Text: text}, next)
}

func (s *store) createScheduledPayload(ctx context.Context, owner int64, kind, spec, conv string, content schedPayload, next time.Time) (schedRow, error) {
	var x schedRow
	id := randomID()
	payload, err := s.sealJSON(schedBinding(owner, id), content)
	if err != nil {
		return x, err
	}
	err = s.scoped(ctx, owner, func(tx pgx.Tx) error {
		if kind == interestBriefKind {
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", owner); err != nil {
				return err
			}
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM webchat.scheduled WHERE owner_id=$1 AND kind='interest_brief' AND status IN ('active','paused'))`, owner).Scan(&exists); err != nil {
				return err
			}
			if exists {
				return errConflict
			}
		}
		if kind == gmailBriefKind {
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", owner); err != nil {
				return err
			}
			if err := s.checkBriefGrants(ctx, tx, owner, content.Mail); err != nil {
				return err
			}
			var sealed []byte
			err := scanSched(tx.QueryRow(ctx, "SELECT "+schedFields+",payload FROM webchat.scheduled WHERE owner_id=$1 AND kind='gmail_brief' AND status IN ('active','paused') LIMIT 1 FOR UPDATE", owner), &x, &sealed)
			if err == nil {
				var prior schedPayload
				if x.Status == "active" && x.Spec == spec && s.openJSON(schedBinding(owner, x.ID), sealed, &prior) == nil && slices.Equal(prior.Mail, content.Mail) {
					return nil
				}
				return errConflict
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		var active int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM webchat.scheduled WHERE owner_id=$1 AND status='active'", owner).Scan(&active); err != nil {
			return err
		}
		if active >= 50 {
			return errors.New("scheduled task limit reached")
		}
		return scanSched(tx.QueryRow(ctx, `INSERT INTO webchat.scheduled(owner_id,id,kind,spec,conversation_id,next_run_at,status,payload)
			VALUES($1,$2,$3,$4,$5,$6,'active',$7) RETURNING `+schedFields,
			owner, id, kind, spec, conv, next.UTC(), payload), &x)
	})
	return x, err
}

// scheduledUpdate applies pause/resume/cancel with status guards. Resuming
// recomputes nothing: the stored next_run_at may already be past, so the next
// scheduler tick fires it immediately, matching the interactive surfaces.
func (s *store) scheduledUpdate(ctx context.Context, owner int64, id, action string) (schedRow, error) {
	var x schedRow
	var target string
	switch action {
	case "pause":
		target = "paused"
	case "resume":
		target = "active"
	case "cancel":
		target = "cancelled"
	default:
		return x, errInvalid
	}
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		if err := scanSched(tx.QueryRow(ctx, `UPDATE webchat.scheduled SET status=$3
		WHERE owner_id=$1 AND id=$2 AND status IN ('active','paused') RETURNING `+schedFields, owner, id, target), &x); err != nil {
			return err
		}
		if x.Kind == interestBriefKind && target != "active" {
			if _, err := tx.Exec(ctx, `DELETE FROM webchat.push_queue WHERE owner_id=$1 AND event_id IN
				(SELECT id FROM webchat.agent_events WHERE owner_id=$1 AND interest_schedule_id=$2)`, owner, id); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE webchat.agent_events SET bark_due=NULL
				WHERE owner_id=$1 AND interest_schedule_id=$2`, owner, id)
			return err
		}
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return x, errMissing
	}
	return x, err
}

// scheduledAdvance records an unsuccessful run and moves the task to its next slot (or a terminal
// status) inside the owner's scope. It only applies while the task is still
// active, so a user cancel during execution is never resurrected.
func (s *store) scheduledAdvance(ctx context.Context, owner int64, id string, fireAt time.Time, next time.Time, terminal string) error {
	return s.scoped(ctx, owner, func(tx pgx.Tx) error {
		var status string
		if terminal != "" {
			status = terminal
		} else {
			status = "active"
		}
		tag, err := tx.Exec(ctx, `UPDATE webchat.scheduled
			SET status=$3, next_run_at=$4, last_run_at=$5, last_error_at=now(), runs=runs+1, claimed_until=NULL
			WHERE owner_id=$1 AND id=$2 AND status='active' AND next_run_at=$5`,
			owner, id, status, next.UTC(), fireAt.UTC())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errConflict
		}
		return s.recordAgentEvent(ctx, tx, owner, eventID("schedule-issue", fmt.Sprintf("%s/%d", id, fireAt.UnixMicro())), true, terminal == "failed",
			agentEvent{Outcome: "failed", Title: "定时任务未能交付", Detail: "可以查看任务状态和下次运行时间。", Target: id, TargetKind: "schedule"})
	})
}

// scheduledDeliver atomically appends the reminder turn and advances the
// task, so a delivered result and its schedule bookkeeping commit together.
func (s *store) scheduledDeliver(ctx context.Context, owner int64, id, conv string, t turn, fireAt, next time.Time, terminal string) error {
	return s.commitScheduled(ctx, owner, id, conv, t, fireAt, next, terminal, nil)
}

func (s *store) commitScheduled(ctx context.Context, owner int64, id, conv string, t turn, fireAt, next time.Time, terminal string, brief *briefRun) error {
	t.Automatic = true
	return s.scoped(ctx, owner, func(tx pgx.Tx) error {
		var active bool
		if err := tx.QueryRow(ctx, `SELECT status='active' AND next_run_at=$3 AND conversation_id=$4 FROM webchat.scheduled WHERE owner_id=$1 AND id=$2 FOR UPDATE`, owner, id, fireAt.UTC(), conv).Scan(&active); err != nil {
			return err
		}
		if !active {
			return errConflict
		}
		status := "active"
		if terminal != "" {
			status = terminal
		}
		if brief != nil {
			if err := s.checkBriefGrants(ctx, tx, owner, brief.used); err != nil {
				return err
			}
			state, err := s.sealJSON(briefBinding(owner, id), brief.progress)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "UPDATE webchat.scheduled SET brief_progress=$3 WHERE owner_id=$1 AND id=$2", owner, id, state); err != nil {
				return err
			}
		}
		if err := s.appendTurnTx(ctx, tx, owner, conv, t); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE webchat.scheduled
			SET status=$3, next_run_at=$4, last_run_at=$5, last_delivery_at=now(), runs=runs+1, claimed_until=NULL
			WHERE owner_id=$1 AND id=$2`, owner, id, status, next.UTC(), fireAt.UTC())
		if err != nil {
			return err
		}
		return s.recordAgentEvent(ctx, tx, owner, eventID("scheduled", fmt.Sprintf("%s/%d", id, fireAt.UnixMicro())), false, true,
			agentEvent{Target: conv, TargetKind: "turn", Outcome: "completed", Revision: t.Revision})
	})
}

func (s *store) scheduledReschedule(ctx context.Context, owner int64, id, spec string, next time.Time) (schedRow, error) {
	var row schedRow
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		var kind string
		if err := tx.QueryRow(ctx, "SELECT kind FROM webchat.scheduled WHERE owner_id=$1 AND id=$2", owner, id).Scan(&kind); err != nil {
			return err
		}
		if kind == interestBriefKind && !interestDailyCanonical.MatchString(spec) {
			return errInvalid
		}
		return scanSched(tx.QueryRow(ctx, `UPDATE webchat.scheduled SET spec=$3,next_run_at=$4,claimed_until=NULL
			WHERE owner_id=$1 AND id=$2 AND status IN ('active','paused')
			RETURNING `+schedFields, owner, id, spec, next.UTC()), &row)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		err = errMissing
	}
	return row, err
}
