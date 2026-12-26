package workflow

import (
	"time"
)

// Event contains bounded machine metadata only. Never include inputs, handler
// names, scope IDs, tokens, checkpoints or provider responses. Step is 1-based.
type Event struct {
	Seq          uint64    `json:"seq"`
	At           time.Time `json:"at"`
	Kind         string    `json:"kind"`
	Step         int       `json:"step,omitempty"`
	Code         Code      `json:"code,omitempty"`
	Attempt      int       `json:"attempt,omitempty"`
	DurationUS   int64     `json:"duration_us,omitempty"`
	Compensating bool      `json:"compensating,omitempty"`
}

const MaxEvents = 128

func (r *Run) record(kind string, i int, now time.Time, code Code, elapsed time.Duration) {
	seq := uint64(1)
	if n := len(r.Events); n > 0 {
		seq = r.Events[n-1].Seq + 1
	}
	event := Event{Seq: seq, At: now, Kind: kind, Step: i + 1, Code: code, DurationUS: max(0, elapsed.Microseconds()), Compensating: r.Status == Compensating}
	if i >= 0 {
		s := r.Steps[i]
		event.Attempt = s.Attempts
		if event.Compensating {
			event.Attempt = s.UndoAttempts
		}
	}
	if len(r.Events) >= MaxEvents {
		copy(r.Events, r.Events[len(r.Events)-MaxEvents+1:])
		r.Events = r.Events[:MaxEvents-1]
	}
	r.Events = append(r.Events, event)
}
