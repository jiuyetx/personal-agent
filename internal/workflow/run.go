// Package workflow implements a serializable, clock-driven workflow. The host
// owns storage and locks. Persist a claim before dispatching registered work,
// then commit its result and any outbox messages together under the same lock.
package workflow

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"time"

	"personal-agent/internal/observe"
)

type Scope struct{ Owner, Project string }

type Status string

const (
	Active    Status = "active"
	Paused    Status = "paused"
	Failed    Status = "failed"
	Completed Status = "completed"
	Cancelled Status = "cancelled"
	Expired   Status = "expired"
)

const (
	MaxSteps    = 32
	MaxAttempts = 3
	Lease       = 30 * time.Second
)

// Needs references earlier steps by zero-based index. Delay starts when
// the last dependency completes, never when a worker happens to wake up.
type Spec struct {
	Name  string
	Needs []int         `json:",omitempty"`
	Delay time.Duration `json:",omitempty"`
}

type Step struct {
	Spec
	Next                  time.Time `json:",omitzero"`
	LeaseUntil            time.Time `json:",omitzero"`
	Token                 string    `json:",omitempty"`
	Finished              time.Time `json:",omitzero"`
	Attempts, Consecutive int
	Code                  Code   `json:",omitempty"`
	Checkpoint            string `json:",omitempty"`
	DurationMS            int64
	Reversible            bool      `json:",omitempty"`
	UndoAttempts          int       `json:",omitempty"`
	UndoCode              Code      `json:",omitempty"`
	Undone                time.Time `json:",omitzero"`
}

type Run struct {
	ID                         string
	Scope                      Scope
	Kind                       string
	Input                      string
	Created, Updated, Deadline time.Time
	Status                     Status
	FailedAt                   int `json:",omitempty"` // one-based failed step
	Steps                      []Step
	Events                     []Event         `json:",omitempty"`
	Undo                       []int           `json:",omitempty"`
	RollbackTo                 Status          `json:",omitempty"`
	CleanupUntil               time.Time       `json:",omitzero"`
	Trace                      *observe.Record `json:",omitempty"`
}

type Claim struct {
	ID    string
	Scope Scope
	Step  int
	Token string
}

type Code string

const (
	Success     Code = "ok"
	Unchanged   Code = "unchanged"
	Unavailable Code = "unavailable"
	Timeout     Code = "timeout"
	Invalid     Code = "invalid"
	NoData      Code = "no_data"
	Changed     Code = "changed"
)

// Result contains only a machine code, optional opaque checkpoint and next
// poll delay. Provider errors and private outputs stay out of the run trace.
type Result struct {
	Code       Code
	Checkpoint string
	PollAfter  time.Duration
}

func nonce() string {
	var b [10]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func New(scope Scope, kind, input string, specs []Spec, now, deadline time.Time) (Run, error) {
	if scope.Owner == "" || kind == "" || len(input) > 2048 || len(specs) == 0 || len(specs) > MaxSteps || now.IsZero() || !deadline.After(now) {
		return Run{}, errors.New("invalid workflow")
	}
	r := Run{ID: nonce(), Scope: scope, Kind: kind, Input: input, Created: now, Updated: now, Deadline: deadline, Status: Active}
	for i, spec := range specs {
		if spec.Name == "" || spec.Delay < 0 || spec.Delay >= deadline.Sub(now) || len(spec.Needs) > i {
			return Run{}, errors.New("invalid step")
		}
		for j, n := range spec.Needs {
			if n < 0 || n >= i || slices.Contains(spec.Needs[:j], n) {
				return Run{}, errors.New("invalid dependency")
			}
		}
		spec.Needs = slices.Clone(spec.Needs)
		r.Steps = append(r.Steps, Step{Spec: spec})
	}
	r.schedule()
	return r, nil
}

func (r *Run) schedule() {
	done := true
	for i := range r.Steps {
		s := &r.Steps[i]
		if !s.Finished.IsZero() {
			continue
		}
		done = false
		if !s.Next.IsZero() {
			continue
		}
		start := r.Created
		for _, dep := range s.Needs {
			end := r.Steps[dep].Finished
			if end.IsZero() {
				start = time.Time{}
				break
			}
			if end.After(start) {
				start = end
			}
		}
		if !start.IsZero() {
			s.Next = start.Add(s.Delay)
		}
	}
	if done {
		r.Status = Completed
	}
}

func (r Run) Live() bool {
	return r.Status == Active || r.Status == Paused || r.Status == Failed || r.Status == Compensating || r.Status == CompensationFailed
}

func (r *Run) release() {
	for i := range r.Steps {
		r.Steps[i].Token = ""
		r.Steps[i].LeaseUntil = time.Time{}
	}
}

// Due is a cheap check before acquiring a database lock. A run owns at most
// one lease at a time. Independent branches can advance while another waits.
func (r Run) Due(now time.Time) bool {
	if !r.Live() || r.Status == CompensationFailed {
		return false
	}
	if !now.Before(r.limit()) {
		return true
	}
	if r.Status == Compensating {
		if len(r.Undo) == 0 {
			return false
		}
		s := r.Steps[r.Undo[len(r.Undo)-1]]
		if s.Token != "" {
			return !now.Before(s.LeaseUntil)
		}
		return !now.Before(s.Next)
	}
	if r.Status != Active {
		return false
	}
	ready := false
	for _, s := range r.Steps {
		if s.Token != "" {
			return !now.Before(s.LeaseUntil)
		}
		if s.Finished.IsZero() && !s.Next.IsZero() && !now.Before(s.Next) {
			ready = true
		}
	}
	return ready
}

// Recover handles both process loss and worker timeouts. A late completion
// cannot reenter the workflow even if its former step has been claimed again.
func (r *Run) Recover(now time.Time) bool {
	if !r.Live() || r.Status == CompensationFailed {
		return false
	}
	if !now.Before(r.limit()) {
		if r.Status == Compensating {
			r.cleanupFailure(-1, now, Timeout)
		} else {
			r.record("expire", -1, now, Timeout, 0)
			r.stop(Expired, now)
		}
		return true
	}
	if r.Status != Active && r.Status != Compensating {
		return false
	}
	for i := range r.Steps {
		s := &r.Steps[i]
		if s.Token != "" && !now.Before(s.LeaseUntil) {
			r.apply(i, Result{Code: Timeout}, now)
			return true
		}
	}
	return false
}

func (r *Run) Claim(now time.Time) (Claim, bool) {
	if !r.Due(now) || !now.Before(r.limit()) {
		return Claim{}, false
	}
	if r.Status == Compensating {
		i := r.Undo[len(r.Undo)-1]
		if r.Steps[i].Token != "" {
			return Claim{}, false
		}
		r.Steps[i].UndoAttempts++
		return r.acquire(i, now), true
	}
	chosen := -1
	for i, s := range r.Steps {
		if s.Token != "" {
			return Claim{}, false
		}
		if !s.Finished.IsZero() || s.Next.IsZero() || now.Before(s.Next) {
			continue
		}
		if chosen < 0 || s.Next.Before(r.Steps[chosen].Next) {
			chosen = i
		}
	}
	if chosen < 0 {
		return Claim{}, false
	}
	r.Steps[chosen].Attempts++
	return r.acquire(chosen, now), true
}

func (r *Run) acquire(i int, now time.Time) Claim {
	s := &r.Steps[i]
	s.Token, s.LeaseUntil = nonce(), now.Add(Lease)
	r.Updated = now
	r.record("claim", i, now, "", 0)
	return Claim{r.ID, r.Scope, i, s.Token}
}

func (r Run) Owns(c Claim) bool {
	active := r.Status == Active || r.Status == Compensating && len(r.Undo) > 0 && r.Undo[len(r.Undo)-1] == c.Step
	return active && c.ID == r.ID && c.Scope == r.Scope && c.Step >= 0 && c.Step < len(r.Steps) &&
		c.Token != "" && c.Token == r.Steps[c.Step].Token
}

func (r *Run) Finish(c Claim, result Result, now time.Time) bool {
	if !r.Owns(c) || !now.Before(r.limit()) || !now.Before(r.Steps[c.Step].LeaseUntil) {
		return false
	}
	r.apply(c.Step, result, now)
	return true
}

func (r *Run) apply(i int, result Result, now time.Time) {
	s := &r.Steps[i]
	elapsed := now.Sub(s.LeaseUntil.Add(-Lease))
	s.Token, s.LeaseUntil = "", time.Time{}
	r.Updated = now
	if r.Status == Compensating {
		r.undoResult(i, result, now, elapsed)
		return
	}
	s.DurationMS = max(0, elapsed.Milliseconds())
	if result.Code == Success || result.Code == Timeout || result.Code == Unavailable || result.Checkpoint != "" {
		r.remember(i)
	}
	if len(result.Checkpoint) > 256 || result.Code == Unchanged && result.PollAfter < time.Second {
		result = Result{Code: Invalid}
	}
	switch result.Code {
	case Success, Unchanged, Unavailable, Timeout, Changed, NoData, Invalid:
	default:
		result.Code = Invalid
	}
	s.Code = result.Code
	if s.Reversible && result.Checkpoint != "" {
		s.Checkpoint = result.Checkpoint
	}
	kind := "finish"
	if s.Code == Timeout {
		kind = "timeout"
	}
	r.record(kind, i, now, s.Code, elapsed)
	switch result.Code {
	case Success:
		s.Finished, s.Checkpoint, s.Next = now, result.Checkpoint, time.Time{}
		s.Consecutive = 0
		r.schedule()
	case Unchanged:
		s.Next = now.Add(result.PollAfter)
		s.Consecutive = 0
	case Unavailable, Timeout:
		s.Consecutive++
		if s.Consecutive < MaxAttempts {
			r.backoff(i, now, s.Code)
			return
		}
		r.Status = Failed
	case Changed, NoData, Invalid:
		r.Status = Failed
	}
	if r.Status == Failed {
		r.FailedAt = i + 1
		r.stop(Failed, now)
	}
}

// Control invalidates in-flight claims. Resume keeps wall-clock due times;
// retry only resets the failed attempt budget, never completed checkpoints.
func (r *Run) Control(action string, now time.Time) bool {
	if r.Status == CompensationFailed && action == "retry" && len(r.Undo) > 0 {
		r.Status, r.Updated, r.CleanupUntil = Compensating, now, now.Add(cleanupWindow)
		r.nextUndo(now)
		r.record("retry", r.Undo[len(r.Undo)-1], now, "", 0)
		return true
	}
	if !r.Live() || r.Status == Compensating || r.Status == CompensationFailed || !now.Before(r.Deadline) {
		return false
	}
	switch {
	case action == "pause" && r.Status == Active:
		for _, s := range r.Steps {
			if s.Token != "" && s.Reversible {
				return false
			}
		}
		r.Status = Paused
	case action == "resume" && r.Status == Paused:
		r.Status = Active
	case action == "cancel":
		r.record(action, -1, now, "", 0)
		r.stop(Cancelled, now)
		return true
	case action == "retry" && r.Status == Failed:
		if r.FailedAt < 1 || r.FailedAt > len(r.Steps) {
			return false
		}
		s := &r.Steps[r.FailedAt-1]
		s.Next, s.Consecutive = now, 0
		r.Status, r.FailedAt = Active, 0
	default:
		return false
	}
	r.record(action, -1, now, "", 0)
	r.release()
	r.Updated = now
	return true
}
