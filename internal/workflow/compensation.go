package workflow

import (
	"slices"
	"time"
)

const (
	Compensating       Status = "compensating"
	Compensated        Status = "compensated"
	CompensationFailed Status = "compensation_failed"
	// Expired forward work must never resume. Cleanup has a separate bound.
	cleanupWindow = 20 * time.Minute
)

func (r Run) limit() time.Time {
	if r.Status == Compensating {
		return r.CleanupUntil
	}
	return r.Deadline
}

// Track actual execution order, which can differ from plan order when a
// dependency or retry delays one branch. Each effect can be undone only once.
func (r *Run) remember(i int) {
	if !r.Steps[i].Reversible {
		return
	}
	if prev := slices.Index(r.Undo, i); prev >= 0 {
		r.Undo = slices.Delete(r.Undo, prev, prev+1)
	}
	r.Undo = append(r.Undo, i)
}

// stop starts rollback on terminal failure, cancellation or expiry. For an
// interrupted write we wait out the old lease and reconcile by ForwardKey.
func (r *Run) stop(reason Status, now time.Time) {
	start := now
	for i, s := range r.Steps {
		if s.Token != "" && s.Reversible {
			r.remember(i)
			if s.LeaseUntil.After(start) {
				start = s.LeaseUntil
			}
		}
	}
	r.release()
	r.Updated = now
	if len(r.Undo) == 0 {
		r.Status = reason
		return
	}
	r.Status, r.RollbackTo = Compensating, reason
	r.CleanupUntil = start.Add(cleanupWindow)
	r.nextUndo(start)
}

func (r *Run) nextUndo(at time.Time) {
	i := r.Undo[len(r.Undo)-1]
	s := &r.Steps[i]
	s.Next, s.Consecutive = at, 0
}

func (r *Run) cleanupFailure(i int, now time.Time, code Code) {
	r.release()
	r.record("compensation_failed", i, now, code, 0)
	r.Status, r.Updated = CompensationFailed, now
}

func (r *Run) undoResult(i int, result Result, now time.Time, elapsed time.Duration) {
	s := &r.Steps[i]
	code := result.Code
	switch code {
	case Success, Unavailable, Timeout, Invalid, Changed, NoData:
	default:
		code = Invalid
	}
	s.UndoCode = code
	r.record("compensate", i, now, code, elapsed)
	switch code {
	case Success:
		s.Undone = now
		s.Next = time.Time{}
		r.Undo = r.Undo[:len(r.Undo)-1]
		if len(r.Undo) > 0 {
			r.nextUndo(now)
			return
		}
		r.record("compensated", -1, now, Success, 0)
		r.Status = r.RollbackTo
		if r.Status == Failed {
			r.Status = Compensated
		}
	case Timeout, Unavailable:
		s.Consecutive++
		if s.Consecutive < MaxAttempts {
			r.backoff(i, now, code)
			return
		}
		fallthrough
	default:
		r.cleanupFailure(i, now, code)
	}
}

func (r *Run) backoff(i int, now time.Time, code Code) {
	s := &r.Steps[i]
	s.Next = now.Add(5 * time.Second << (s.Consecutive - 1))
	r.record("retry", i, now, code, 0)
}
