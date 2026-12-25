package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// Job is an isolated snapshot of an already-persisted claim. Key is stable
// across retries and lease recovery. Undo gets its own key and the original
// ForwardKey so it can reconcile an interrupted write with no checkpoint.
type Job struct {
	Claim           Claim
	Input           string
	Step            Step
	Steps           []Step
	Key, ForwardKey string
	Compensating    bool
}

// Handlers enforce the host's policy at execution time, honor cancellation
// and deduplicate writes by Key. Undo must be safe if the original side
// effect never took place. Neither handler may trust user-provided step names.
type Handler func(context.Context, Job) Result

type binding struct{ do, undo Handler }
type route struct{ kind, name string }

// Executor is an allowlist owned by one host. It contains no credentials,
// storage or mutable task state. Different hosts use different instances.
type Executor struct {
	mu       sync.RWMutex
	handlers map[route]binding
}

func NewExecutor() *Executor {
	return &Executor{handlers: make(map[route]binding)}
}

func (e *Executor) Register(kind, name string, do, undo Handler) error {
	if kind == "" || name == "" || do == nil {
		return errors.New("invalid workflow handler")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	k := route{kind, name}
	if _, ok := e.handlers[k]; ok {
		return errors.New("duplicate workflow handler")
	}
	e.handlers[k] = binding{do, undo}
	return nil
}

func (e *Executor) lookup(kind, step string) binding {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.handlers[route{kind, step}]
}

// New binds the task's recovery policy at creation. A changed registration
// cannot silently enable writes or discard a required compensator on resume.
func (e *Executor) New(scope Scope, kind, input string, specs []Spec, now, deadline time.Time) (Run, error) {
	r, err := New(scope, kind, input, specs, now, deadline)
	if err != nil {
		return Run{}, err
	}
	for i := range r.Steps {
		b := e.lookup(kind, r.Steps[i].Name)
		if b.do == nil {
			return Run{}, errors.New("unregistered workflow step")
		}
		r.Steps[i].Reversible = b.undo != nil
	}
	return r, nil
}

// Snapshot detaches a claimed task before a worker leaves the storage lock.
// Trace and event history are for the host, not step handlers.
func (r Run) Snapshot() Run {
	r.Trace, r.Events, r.Undo = nil, nil, slices.Clone(r.Undo)
	r.Steps = slices.Clone(r.Steps)
	for i := range r.Steps {
		r.Steps[i].Needs = slices.Clone(r.Steps[i].Needs)
	}
	return r
}

// Execute must run after committing Claim, outside any transaction. The host
// reloads the task under the same scope and calls Finish atomically afterwards.
func (e *Executor) Execute(ctx context.Context, r Run, c Claim) Result {
	return e.ExecuteAt(ctx, r, c, time.Now())
}

// ExecuteAt accepts a host clock so worker dispatch and lease checks agree.
func (e *Executor) ExecuteAt(ctx context.Context, r Run, c Claim, now time.Time) Result {
	if !r.Owns(c) {
		return Result{Code: Invalid}
	}
	step := r.Steps[c.Step]
	b := e.lookup(r.Kind, step.Name)
	if b.do == nil || step.Reversible != (b.undo != nil) {
		return Result{Code: Invalid}
	}
	left := min(r.limit().Sub(now), step.LeaseUntil.Sub(now))
	if ctx.Err() != nil || left <= 0 {
		return Result{Code: Timeout}
	}
	ctx, cancel := context.WithTimeout(ctx, min(left, Lease))
	defer cancel()
	key := fmt.Sprintf("%s/%d", r.ID, c.Step+1)
	steps := r.Snapshot().Steps
	job := Job{Claim: c, Input: r.Input, Step: steps[c.Step], Steps: steps, Key: key, ForwardKey: key, Compensating: r.Status == Compensating}
	fn := b.do
	if job.Compensating {
		if b.undo == nil {
			return Result{Code: Invalid}
		}
		job.Key += "/undo"
		fn = b.undo
	}
	res := fn(ctx, job)
	if ctx.Err() != nil {
		return Result{Code: Timeout}
	}
	return res
}
