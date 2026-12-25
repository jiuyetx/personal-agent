// Package workflow describes scoped background task checkpoints.
package workflow

import "time"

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
}

type Code string

func (r Run) Live() bool { return r.Status == Active || r.Status == Paused || r.Status == Failed }
