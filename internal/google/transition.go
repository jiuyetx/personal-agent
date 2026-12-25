package google

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"personal-agent/internal/observe"
)

var ErrStaleRevision = errors.New("google workflow revision changed")

type phase string

const (
	generating   phase = "generating"
	validated    phase = "validated"
	failed       phase = "failed"
	pending      phase = "pending"
	callingAPI   phase = "calling_api"
	verifying    phase = "verifying"
	verified     phase = "verified"
	compensating phase = "compensating"
	compensated  phase = "compensated"
	completed    phase = "completed"
	needsReview  phase = "needs_review"
	closed       phase = "closed"
)

// Event stores only metadata. The receipt, approved parameters, provider
// references and model text are kept in the encrypted account state.
type Event struct {
	ID, Stage, Outcome string
	Phase              phase
	ElapsedMS          int64
}

// StageHealth is a fixed-label aggregate over completed stage attempts.
type StageHealth struct {
	Stage                string
	Count, Errors, P95MS int64
}

func (h StageHealth) FailureAlert() bool {
	return h.Count >= 5 && 100*h.Errors >= 20*h.Count
}

func (h StageHealth) LatencyAlert() bool {
	switch h.Stage {
	case "llm", "api", "verify", "compensate":
		return h.P95MS >= 10_000
	}
	return false
}

type healthStore interface {
	GoogleWorkflowHealth(context.Context, string) ([]StageHealth, error)
}

func (r *run) transition(id, stage, outcome string, to phase, start time.Time) error {
	event := Event{id, stage, outcome, to, time.Since(start).Milliseconds()}
	dbStart := time.Now()
	raw, err := json.Marshal(r.state)
	if err != nil {
		return unavailable
	}
	err = r.db.GoogleTransition(r.ctx, r.owner, r.revision, r.Seal("state", raw), event)
	observe.Step(r.ctx, "store", dbStart, err, 0)
	if err != nil {
		// The caller must leave this snapshot alone on failure. A subsequent
		// invocation reloads the authoritative revision before taking action.
		if !errors.Is(err, ErrStaleRevision) {
			slog.Warn("Google workflow state commit failed", "stage", stage, "phase", to)
		}
		if errors.Is(err, ErrStaleRevision) {
			return ErrStaleRevision
		}
		return changed
	}
	r.revision++
	if to == needsReview {
		slog.Warn("Google workflow requires reconciliation", "stage", stage, "outcome", outcome)
	}
	if outcome != "started" {
		r.logWorkflowHealth()
	}
	return nil
}

func (r *run) logWorkflowHealth() {
	store, ok := r.db.(healthStore)
	now := time.Now()
	if !ok || now.Before(r.nextHealthCheck) {
		return
	}
	r.nextHealthCheck = now.Add(5 * time.Minute)
	ctx, cancel := context.WithTimeout(r.ctx, time.Second)
	defer cancel()
	stats, err := store.GoogleWorkflowHealth(ctx, r.owner)
	if err != nil {
		return
	}
	for _, h := range stats {
		if h.FailureAlert() || h.LatencyAlert() {
			slog.Warn("Google workflow health threshold exceeded", "stage", h.Stage, "samples", h.Count,
				"errors", h.Errors, "p95_ms", h.P95MS)
		}
	}
}

func (r *run) advance(id string, v receipt, stage, outcome string, to phase, start time.Time) error {
	old, ok := r.Results[id]
	allowed := false
	switch old.Phase {
	case "":
		_, approved := r.Pending[id]
		allowed = !ok && approved && to == callingAPI
	case callingAPI:
		allowed = to == verifying || to == needsReview || to == closed
	case verifying, needsReview:
		allowed = to == verifying || to == compensating || to == needsReview || to == verified || to == closed
	case verified:
		allowed = to == completed || (to == compensated && old.Verify != nil && old.Verify.Restoring)
	case compensating:
		allowed = to == compensating || to == compensated || to == closed
	}
	if !allowed {
		return changed
	}
	approval := r.Pending[id]
	if to == callingAPI {
		delete(r.Pending, id)
	}
	v.Phase = to
	r.Results[id] = v
	eventID := id
	if v.WorkflowID != "" {
		eventID = v.WorkflowID
	}
	if err := r.transition(eventID, stage, outcome, to, start); err != nil {
		if ok {
			r.Results[id] = old
		} else {
			delete(r.Results, id)
			r.Pending[id] = approval
		}
		return err
	}
	return nil
}
