package workflow

import (
	"encoding/json"
	"testing"
	"time"
)

func mustClaim(t *testing.T, r *Run, at time.Time, step int) Claim {
	t.Helper()
	c, ok := r.Claim(at)
	if !ok || c.Step != step || !r.Owns(c) {
		t.Fatalf("not ready for %d: %+v", step, r)
	}
	if _, dup := r.Claim(at); dup {
		t.Fatal("dual lease")
	}
	return c
}

func TestDependenciesAndRecovery(t *testing.T) {
	start := time.Now().UTC()
	owner := Scope{"alice", "go"}
	r, err := New(owner, "demo", "", []Spec{{Name: "read"}, {Name: "check"}, {Name: "report", Needs: []int{0, 1}, Delay: time.Minute}}, start, start.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	old := mustClaim(t, &r, start, 0)
	data, _ := json.Marshal(r)
	r = Run{}
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	now := start.Add(Lease)
	if !r.Due(now) || !r.Recover(now) || r.Finish(old, Result{Code: Success}, now) {
		t.Fatal("lease timeout")
	}
	other := mustClaim(t, &r, now, 1)
	forged := other
	forged.Scope.Owner = "bob"
	if r.Finish(forged, Result{Code: Success}, now) {
		t.Fatal("wrong identity")
	}
	if !r.Finish(other, Result{Code: Success, Checkpoint: "ok"}, now) || r.Due(now) {
		t.Fatal("dependency ignored")
	}
	now = now.Add(5 * time.Second)
	c := mustClaim(t, &r, now, 0)
	if r.Finish(old, Result{Code: Success}, now) || !r.Finish(c, Result{Code: Success}, now) {
		t.Fatal("wrong completion")
	}
	if r.Due(now.Add(time.Minute - time.Nanosecond)) {
		t.Fatal("early timer")
	}
	now = now.Add(time.Minute)
	c = mustClaim(t, &r, now, 2)
	if !r.Control("pause", now) || r.Finish(c, Result{Code: Success}, now) || r.Due(now) {
		t.Fatal("late result survived pause")
	}
	if !r.Control("resume", now) {
		t.Fatal("resume")
	}
	c = mustClaim(t, &r, now, 2)
	if !r.Finish(c, Result{Code: Success}, now) || r.Status != Completed || r.Control("retry", now) || r.Due(now.Add(time.Hour)) {
		t.Fatal(r)
	}
}

func TestRetriesDeadlinesAndValidation(t *testing.T) {
	at := time.Now()
	for _, bad := range [][]Spec{nil, {{Name: "self", Needs: []int{0}}}, {{Name: "a"}, {Name: "b", Needs: []int{-1}}}, {{Name: "a", Delay: -1}}} {
		if _, err := New(Scope{Owner: "a"}, "demo", "", bad, at, at.Add(time.Hour)); err == nil {
			t.Fatal("invalid plan")
		}
	}
	r, _ := New(Scope{Owner: "a"}, "demo", "", []Spec{{Name: "a"}, {Name: "b", Needs: []int{0}}}, at, at.Add(time.Hour))
	r.Finish(mustClaim(t, &r, at, 0), Result{Code: Success, Checkpoint: "saved"}, at)
	for i := 0; i < 3; i++ {
		c := mustClaim(t, &r, at, 1)
		if !r.Finish(c, Result{Code: Unavailable}, at) {
			t.Fatal("failed attempt")
		}
		if i < 2 {
			at = at.Add((5 * time.Second) << i)
			if r.Due(at.Add(-1)) {
				t.Fatal("skipped backoff")
			}
		}
	}
	if r.Status != Failed || r.Due(at) || !r.Control("retry", at) {
		t.Fatal(r)
	}
	c := mustClaim(t, &r, at, 1)
	if r.Steps[0].Checkpoint != "saved" || r.Steps[0].Attempts != 1 || r.Steps[1].Consecutive != 0 {
		t.Fatal("lost checkpoint")
	}
	if !r.Finish(c, Result{Code: Unchanged, PollAfter: time.Minute}, at) || r.Due(at) {
		t.Fatal("poll")
	}
	if !r.Control("pause", at) || !r.Recover(r.Deadline) || r.Status != Expired || r.Control("resume", r.Deadline) {
		t.Fatal("deadline")
	}
}
