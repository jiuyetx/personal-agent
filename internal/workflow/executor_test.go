package workflow

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func register(t *testing.T, e *Executor, kind, name string, run, undo Handler) {
	t.Helper()
	if err := e.Register(kind, name, run, undo); err != nil {
		t.Fatal(err)
	}
}

func restore(t *testing.T, r Run) Run {
	t.Helper()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var copy Run
	if err = json.Unmarshal(raw, &copy); err != nil {
		t.Fatal(err)
	}
	return copy
}

func TestExecutorRejectsUnknownAndForeignClaims(t *testing.T) {
	now := time.Now()
	scope := Scope{Owner: "alice"}
	e := NewExecutor()
	calls := 0
	read := func(ctx context.Context, j Job) Result {
		calls++
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("missing lease")
		}
		j.Steps[0].Name = "corrupt"
		return Result{Code: Success}
	}
	register(t, e, "check", "read", read, nil)
	if e.Register("check", "read", read, nil) == nil || e.Register("check", "missing", nil, nil) == nil {
		t.Fatal("bad registration")
	}
	specs := []Spec{{Name: "read"}}
	if _, err := e.New(scope, "other", "", specs, now, now.Add(time.Hour)); err == nil {
		t.Fatal("cross-kind handler")
	}
	r, err := e.New(scope, "check", "", specs, now, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	c := mustClaim(t, &r, now, 0)
	other := c
	other.Scope.Owner = "bob"
	if e.Execute(t.Context(), r, other).Code != Invalid || e.ExecuteAt(t.Context(), r, c, now.Add(Lease)).Code != Timeout {
		t.Fatal("bad claim executed")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if e.ExecuteAt(ctx, r, c, now).Code != Timeout || calls != 0 {
		t.Fatal("cancel ignored")
	}
	different := NewExecutor()
	register(t, different, "check", "read", read, read)
	if different.Execute(t.Context(), r, c).Code != Invalid || calls != 0 {
		t.Fatal("registration changed on resume")
	}
	frozen := r.Snapshot()
	if !r.Control("cancel", now) || frozen.Status != Active || !frozen.Owns(c) {
		t.Fatal("snapshot was mutated")
	}
	if e.Execute(t.Context(), frozen, c).Code != Success || calls != 1 || frozen.Steps[0].Name != "read" {
		t.Fatal("mutable handler snapshot")
	}
}

func TestExecutorCompensatesInCompletionOrderAfterRestart(t *testing.T) {
	now := time.Now().UTC()
	e := NewExecutor()
	keys := map[int]string{}
	var undone []int
	write := func(ctx context.Context, j Job) Result {
		if j.Compensating || j.Key == "" || j.Key != j.ForwardKey {
			t.Fatal("missing forward key")
		}
		keys[j.Claim.Step] = j.Key
		return Result{Code: Success, Checkpoint: "private-checkpoint"}
	}
	undo := func(ctx context.Context, j Job) Result {
		if !j.Compensating || j.Key == j.ForwardKey || j.ForwardKey != keys[j.Claim.Step] || j.Step.Checkpoint != "private-checkpoint" {
			t.Fatal("lost rollback identity")
		}
		undone = append(undone, j.Claim.Step)
		return Result{Code: Success}
	}
	register(t, e, "sample", "private-name", write, undo)
	register(t, e, "sample", "check", func(context.Context, Job) Result { return Result{Code: Code("private-provider-error")} }, nil)
	r, err := e.New(Scope{Owner: "private-user"}, "sample", "private-input", []Spec{
		{Name: "private-name", Delay: time.Second}, {Name: "private-name"}, {Name: "check", Needs: []int{0, 1}},
	}, now, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{1, 0, 2, 0, 1} {
		r = restore(t, r)
		c := mustClaim(t, &r, now, i)
		r = restore(t, r)
		res := e.ExecuteAt(t.Context(), r, c, now)
		if !r.Finish(c, res, now.Add(time.Millisecond)) || r.Finish(c, res, now.Add(time.Millisecond)) {
			t.Fatal("duplicate result")
		}
		if i == 2 && (r.Status != Compensating || r.Control("resume", now) || r.Control("cancel", now)) {
			t.Fatal("rollback interrupted")
		}
		now = now.Add(time.Second)
	}
	if !slices.Equal(undone, []int{0, 1}) || r.Status != Compensated || r.Live() || r.Control("retry", now) || r.FailedAt != 3 || r.Steps[2].Code != Invalid {
		t.Fatal("rollback outcome", undone, r.Status)
	}
	raw, _ := json.Marshal(r.Events)
	if strings.Contains(string(raw), "private-") || strings.Contains(string(raw), r.ID) {
		t.Fatal("unredacted event")
	}
	if r.Events[1].DurationUS != 1000 || r.Events[1].Step != 2 || r.Events[len(r.Events)-1].Kind != "compensated" {
		t.Fatal(r.Events)
	}
}

func TestExecutorRecoversFailedCompensationWithoutReplayingWrite(t *testing.T) {
	now := time.Now()
	e := NewExecutor()
	var keys []string
	writes := 0
	register(t, e, "demo", "step", func(_ context.Context, j Job) Result {
		writes++
		return Result{Code: Success}
	}, func(_ context.Context, j Job) Result {
		keys = append(keys, j.Key)
		if len(keys) < MaxAttempts {
			return Result{Code: Unavailable}
		}
		return Result{Code: Success}
	})
	r, err := e.New(Scope{Owner: "a"}, "demo", "", []Spec{{Name: "step"}, {Name: "step", Needs: []int{0}}}, now, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	c := mustClaim(t, &r, now, 0)
	r.Finish(c, e.ExecuteAt(t.Context(), r, c, now), now)
	now = r.Deadline
	if !r.Recover(now) || r.Status != Compensating {
		t.Fatal("no deadline compensation")
	}
	abandoned := mustClaim(t, &r, now, 0)
	now = now.Add(Lease)
	r = restore(t, r)
	if !r.Recover(now) || r.Finish(abandoned, Result{Code: Success}, now) {
		t.Fatal("late undo")
	}
	for _, delay := range []time.Duration{5 * time.Second, 10 * time.Second} {
		now = now.Add(delay)
		if r.Due(now.Add(-1)) {
			t.Fatal("missed backoff")
		}
		c = mustClaim(t, &r, now, 0)
		r.Finish(c, e.ExecuteAt(t.Context(), r, c, now), now)
	}
	if r.Status != CompensationFailed || !r.Live() || r.Due(now) || r.Control("cancel", now) {
		t.Fatal("lost unresolved rollback")
	}
	r = restore(t, r)
	if !r.Control("retry", now) {
		t.Fatal("cannot retry undo")
	}
	c = mustClaim(t, &r, now, 0)
	r.Finish(c, e.ExecuteAt(t.Context(), r, c, now), now)
	if r.Status != Expired || writes != 1 || len(keys) != 3 || keys[0] != keys[1] || keys[1] != keys[2] || r.Steps[0].UndoAttempts != 4 || r.Steps[0].Undone.IsZero() {
		t.Fatal("incorrect retry", writes, keys, r.Status)
	}
}

func TestExecutorInterruptedWriteFencedBeforeCancellation(t *testing.T) {
	e := NewExecutor()
	var key string
	register(t, e, "demo", "write", func(_ context.Context, j Job) Result {
		if key != "" && key != j.Key {
			t.Fatal("retry changed idempotency key")
		}
		key = j.Key
		return Result{Code: Timeout}
	}, func(_ context.Context, j Job) Result {
		if key != j.ForwardKey || j.Step.Checkpoint != "" {
			t.Fatal("missing reconciliation key")
		}
		return Result{Code: Success}
	})
	now := time.Now()
	r, err := e.New(Scope{Owner: "a"}, "demo", "", []Spec{{Name: "write"}}, now, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	c := mustClaim(t, &r, now, 0)
	r.Finish(c, e.ExecuteAt(t.Context(), r, c, now), now)
	now = now.Add(5 * time.Second)
	c = mustClaim(t, &r, now, 0)
	e.ExecuteAt(t.Context(), r, c, now)
	if r.Control("pause", now) || !r.Control("cancel", now) || r.Status != Compensating || r.Due(now.Add(Lease-1)) || r.Finish(c, Result{Code: Success}, now) {
		t.Fatal("in-flight write not fenced")
	}
	now = now.Add(Lease)
	c = mustClaim(t, &r, now, 0)
	if !r.Finish(c, e.ExecuteAt(t.Context(), r, c, now), now) || r.Status != Cancelled || len(r.Undo) != 0 {
		t.Fatal("cancel not reconciled")
	}
}

func TestBoundedWorkflowEvents(t *testing.T) {
	now := time.Now()
	r, _ := New(Scope{Owner: "a"}, "poll", "", []Spec{{Name: "step"}}, now, now.Add(time.Hour))
	for range MaxEvents {
		c := mustClaim(t, &r, now, 0)
		r.Finish(c, Result{Code: Unchanged, PollAfter: time.Second}, now)
		now = now.Add(time.Second)
	}
	if len(r.Events) != MaxEvents || r.Events[0].Seq != MaxEvents+1 || r.Events[MaxEvents-1].Seq != 2*MaxEvents {
		t.Fatal("unbounded event stream")
	}
}
