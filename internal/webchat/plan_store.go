package webchat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	planStatusActive                = "active"
	planStatusAwaitingClarification = "awaiting_clarification"
	planStatusDone                  = "done"
	planStatusHalted                = "halted"

	planStepPending = "pending"
	planStepRunning = "running"
	planStepDone    = "done"
	planStepSkipped = "skipped"
	planStepFailed  = "failed"

	planMinSteps        = 2
	planMaxSteps        = 6
	planTTL             = 30 * time.Minute
	planTaintDecayTurns = 3
	planMaxPayloadBytes = 16384
)

type chatPlanStep struct {
	Index      int    `json:"index"`
	Title      string `json:"title"`
	ToolFamily string `json:"tool_family,omitempty"`
	Status     string `json:"status"`
}

type planClarifyOption struct {
	ChoiceID string            `json:"choice_id"`
	Label    string            `json:"label"`
	Params   map[string]string `json:"params,omitempty"`
}

type chatPlanPayload struct {
	Goal           string              `json:"goal,omitempty"`
	Steps          []chatPlanStep      `json:"steps,omitempty"`
	CurrentStep    int                 `json:"current_step,omitempty"`
	ClarifyOptions []planClarifyOption `json:"clarify_options,omitempty"`
	ResolvedParams map[string]string   `json:"resolved_params,omitempty"`
	StallCount     int                 `json:"stall_count,omitempty"`
	ToolFamilies   []string            `json:"tool_families,omitempty"`
	HaltReason     string              `json:"halt_reason,omitempty"`
}

type chatPlan struct {
	OwnerID         int64           `json:"owner_id"`
	ConversationID  string          `json:"conversation_id"`
	Status          string          `json:"status"`
	SourceRevision  int64           `json:"source_revision"`
	TaintedUntilRev int64           `json:"tainted_until_rev"`
	ExpiresAt       time.Time       `json:"expires_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
	Payload         chatPlanPayload `json:"payload"`
}

type planStore interface {
	planLoad(ctx context.Context, owner int64, conv string) (chatPlan, error)
	planSave(ctx context.Context, plan chatPlan) error
	planDelete(ctx context.Context, owner int64, conv string) error
}

func planBinding(owner int64, conv string) []byte {
	return fmt.Appendf(nil, "webchat/plan/v1/%d/%s", owner, conv)
}

func validPlanStatus(status string) bool {
	switch status {
	case planStatusActive, planStatusAwaitingClarification, planStatusDone, planStatusHalted:
		return true
	default:
		return false
	}
}

func (p chatPlan) isExpired(now time.Time) bool {
	return !p.ExpiresAt.IsZero() && !now.Before(p.ExpiresAt)
}

func (p chatPlan) isTainted(rev int64) bool {
	return p.TaintedUntilRev > 0 && rev <= p.TaintedUntilRev
}

func (p chatPlan) canResumeClarification(sourceRev int64, now time.Time) bool {
	return p.Status == planStatusAwaitingClarification &&
		p.SourceRevision == sourceRev &&
		!p.isExpired(now)
}

func (p chatPlan) clarifyOption(choiceID string) (planClarifyOption, bool) {
	id := strings.TrimSpace(choiceID)
	if id == "" {
		return planClarifyOption{}, false
	}
	for _, opt := range p.Payload.ClarifyOptions {
		if opt.ChoiceID == id {
			return opt, true
		}
	}
	return planClarifyOption{}, false
}

func (p *chatPlan) normalize(now time.Time) error {
	if p.OwnerID <= 0 {
		return errMissing
	}
	if !validID.MatchString(p.ConversationID) {
		return errors.New("invalid plan conversation id")
	}
	if !validPlanStatus(p.Status) {
		return fmt.Errorf("invalid plan status %q", p.Status)
	}
	if p.SourceRevision < 0 || p.TaintedUntilRev < 0 {
		return errors.New("invalid negative plan revision")
	}
	if p.Status == planStatusActive || p.Status == planStatusAwaitingClarification {
		if len(p.Payload.Steps) < planMinSteps || len(p.Payload.Steps) > planMaxSteps {
			return fmt.Errorf("active plan must have %d..%d steps, got %d", planMinSteps, planMaxSteps, len(p.Payload.Steps))
		}
	} else if len(p.Payload.Steps) > planMaxSteps {
		return fmt.Errorf("plan exceeds max %d steps", planMaxSteps)
	}
	if len(p.Payload.Steps) > 0 {
		if p.Payload.CurrentStep < 1 {
			p.Payload.CurrentStep = 1
		}
		if p.Payload.CurrentStep > len(p.Payload.Steps) {
			p.Payload.CurrentStep = len(p.Payload.Steps)
		}
		for i := range p.Payload.Steps {
			if p.Payload.Steps[i].Index <= 0 {
				p.Payload.Steps[i].Index = i + 1
			}
			if p.Payload.Steps[i].Status == "" {
				p.Payload.Steps[i].Status = planStepPending
			}
		}
	}
	if p.Payload.StallCount < 0 {
		p.Payload.StallCount = 0
	}
	if p.ExpiresAt.IsZero() {
		p.ExpiresAt = now.UTC().Add(planTTL)
	}
	return nil
}

func taintWatermarkForRev(currentRev int64) int64 {
	if currentRev < 0 {
		return 0
	}
	return currentRev + planTaintDecayTurns
}

func (s *store) planLoad(ctx context.Context, owner int64, conv string) (chatPlan, error) {
	var plan chatPlan
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		var loadErr error
		plan, loadErr = s.planLoadTx(ctx, tx, owner, conv)
		return loadErr
	})
	return plan, err
}

func (s *store) planLoadTx(ctx context.Context, tx pgx.Tx, owner int64, conv string) (chatPlan, error) {
	if owner <= 0 || !validID.MatchString(conv) {
		return chatPlan{}, errMissing
	}
	var plan chatPlan
	var sealed []byte
	err := tx.QueryRow(ctx, `SELECT status, source_revision, tainted_until_rev, expires_at, payload, updated_at
		FROM webchat.chat_plans
		WHERE owner_id=$1 AND conversation_id=$2`, owner, conv).Scan(
		&plan.Status, &plan.SourceRevision, &plan.TaintedUntilRev, &plan.ExpiresAt, &sealed, &plan.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return chatPlan{}, errMissing
		}
		return chatPlan{}, err
	}
	if err := s.openJSON(planBinding(owner, conv), sealed, &plan.Payload); err != nil {
		return chatPlan{}, err
	}
	plan.OwnerID = owner
	plan.ConversationID = conv
	return plan, nil
}

func (s *store) planSave(ctx context.Context, plan chatPlan) error {
	if plan.OwnerID <= 0 {
		return errMissing
	}
	return s.scoped(ctx, plan.OwnerID, func(tx pgx.Tx) error {
		return s.planSaveTx(ctx, tx, plan)
	})
}

func (s *store) planSaveTx(ctx context.Context, tx pgx.Tx, plan chatPlan) error {
	now := time.Now().UTC()
	if err := plan.normalize(now); err != nil {
		return err
	}
	sealed, err := s.sealJSON(planBinding(plan.OwnerID, plan.ConversationID), plan.Payload)
	if err != nil {
		return err
	}
	if len(sealed) > planMaxPayloadBytes {
		return fmt.Errorf("plan payload exceeds %d bytes", planMaxPayloadBytes)
	}
	_, err = tx.Exec(ctx, `INSERT INTO webchat.chat_plans
		(owner_id, conversation_id, status, source_revision, tainted_until_rev, expires_at, payload, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, now())
		ON CONFLICT (owner_id, conversation_id) DO UPDATE SET
			status = EXCLUDED.status,
			source_revision = EXCLUDED.source_revision,
			tainted_until_rev = GREATEST(webchat.chat_plans.tainted_until_rev, EXCLUDED.tainted_until_rev),
			expires_at = EXCLUDED.expires_at,
			payload = EXCLUDED.payload,
			updated_at = now()`,
		plan.OwnerID, plan.ConversationID, plan.Status, plan.SourceRevision, plan.TaintedUntilRev, plan.ExpiresAt.UTC(), sealed,
	)
	return err
}

// planMarkTaintedTx advances tainted_until_rev monotonically without clobbering
// an active plan payload; if no plan row exists yet, it inserts a minimal done
// carrier row so subsequent turns inherit the 3-turn taint decay window.
func (s *store) planMarkTaintedTx(ctx context.Context, tx pgx.Tx, owner int64, conv string, currentRev int64, now time.Time) error {
	if owner <= 0 || !validID.MatchString(conv) {
		return errMissing
	}
	if currentRev < 0 {
		return errors.New("invalid negative plan revision")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	until := taintWatermarkForRev(currentRev)
	sealed, err := s.sealJSON(planBinding(owner, conv), chatPlanPayload{})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO webchat.chat_plans
		(owner_id, conversation_id, status, source_revision, tainted_until_rev, expires_at, payload, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, now())
		ON CONFLICT (owner_id, conversation_id) DO UPDATE SET
			tainted_until_rev = GREATEST(webchat.chat_plans.tainted_until_rev, EXCLUDED.tainted_until_rev),
			updated_at = now()`,
		owner, conv, planStatusDone, currentRev, until, now.UTC().Add(planTTL), sealed,
	)
	return err
}

// planDelete removes the entire row including tainted_until_rev. Callers must
// only use this for explicit conversation/data deletion — never for normal plan
// completion or expiry (use planSaveTx with status=done to preserve the 3-turn
// cross-turn taint decay watermark).
func (s *store) planDelete(ctx context.Context, owner int64, conv string) error {
	if owner <= 0 || !validID.MatchString(conv) {
		return errMissing
	}
	return s.scoped(ctx, owner, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM webchat.chat_plans WHERE owner_id=$1 AND conversation_id=$2`, owner, conv)
		return err
	})
}
