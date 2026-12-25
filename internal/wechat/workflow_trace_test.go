package wechat

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"personal-agent/internal/observe"
	"personal-agent/internal/workflow"
)

func TestAuditWorkflowTraceContinuity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trace")
	ctx, err := observe.WithJournal(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sends.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"ret":0}`)
	}))
	defer server.Close()
	b := fixture(t)
	b.Account.Base = server.URL
	b.Project = "demo"
	m := inbound(t)
	m.Items[0].Text.Text = "/task review 25m 茶会"
	at := time.Now()
	if err = b.acceptAt(ctx, m, at); err != nil {
		t.Fatal(err)
	}
	b = restart(t, b)
	if len(b.Pending) != 1 || b.Pending[0].Trace == nil {
		t.Fatal("missing command trace")
	}
	req := b.Pending[0].Trace.ID
	if !strings.Contains(flowDetails(b.Workflows[0]), "/trace "+req) {
		t.Fatal("task status does not link to trace")
	}
	step := func(now time.Time) {
		t.Helper()
		j, err := b.claimWorkflow(ctx, now)
		if err != nil || j.claim.ID == "" {
			t.Fatal("claim failed", err)
		}
		result := runFlowStep(ctx, b.app.Index, j, now)
		if err = b.finishWorkflow(ctx, result, now); err != nil {
			t.Fatal(err)
		}
		if err = b.finishWorkflow(ctx, result, now); err != nil {
			t.Fatal(err)
		}
		b = restart(t, b)
		if d := b.Pending[len(b.Pending)-1]; d.Trace == nil || d.Trace.ID != req {
			t.Fatal("notification not linked to creation")
		}
	}

	// Deliver an older acknowledgment only after the worker has committed a
	// step. Even a retry after restart must preserve that step.
	step(at)
	if len(b.Pending) != 2 || !strings.Contains(observe.Query(ctx, req), "workflow.select") {
		t.Fatal("missing first step or notification")
	}
	if err = b.flush(ctx, at); err != nil || len(b.Pending) != 2 {
		t.Fatal("expected transient failure", err)
	}
	b = restart(t, b)
	if err = b.flush(ctx, at.Add(time.Minute)); err != nil || len(b.Pending) != 0 {
		t.Fatal(err)
	}
	step(at.Add(25 * time.Minute))
	step(at.Add(27 * time.Minute))
	if err = b.flush(ctx, at.Add(28*time.Minute)); err != nil || len(b.Pending) != 0 {
		t.Fatal(err)
	}
	text := observe.Query(ctx, req)
	for name, expected := range map[string]int{"workflow.search allow": 3, "workflow.wait": 3, "workflow.select": 1, "workflow.recall": 1, "workflow.verify": 1, "delivery": 5, "状态 200": 1} {
		if strings.Count(text, name) != expected {
			t.Fatalf("expected %d %s in %s", expected, name, text)
		}
	}
	if !strings.Contains(observe.Query(ctx, "stats"), "最近 1 条 · 已完成 1 · 成功 1") {
		t.Fatal("unexpected detached trace")
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil || len(files) == 0 {
		t.Fatal("missing trace journal", err)
	}
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"茶会", "蓝色", b.Workflows[0].ID, b.Workflows[0].Scope.Owner, "demo", "dummy", string(m.ID)} {
			if strings.Contains(string(data), secret) {
				t.Fatal("private workflow data in trace")
			}
		}
	}
}

func TestWorkflowTraceLeaseAndCancel(t *testing.T) {
	ctx, err := observe.WithJournal(t.Context(), filepath.Join(t.TempDir(), "trace"))
	if err != nil {
		t.Fatal(err)
	}
	b := fixture(t)
	b.Project = "demo"
	now := time.Now()
	m := inbound(t)
	m.Items[0].Text.Text = "/task watch 1m 1h 茶会"
	if err := b.acceptAt(ctx, m, now); err != nil {
		t.Fatal(err)
	}
	req := b.Pending[0].Trace.ID
	job, err := b.claimWorkflow(ctx, now)
	if err != nil || job.claim.ID == "" {
		t.Fatal(err)
	}
	b = restart(t, b)
	now = now.Add(workflow.Lease)
	if _, err := b.claimWorkflow(ctx, now); err != nil {
		t.Fatal(err)
	}
	m.ID = json.RawMessage("27")
	m.Items[0].Text.Text = "/task cancel " + job.claim.ID
	if err := b.acceptAt(ctx, m, now); err != nil {
		t.Fatal(err)
	}
	before := observe.Query(ctx, req)
	if !strings.Contains(before, "workflow.backoff") || !strings.Contains(before, "workflow.timeout") || !strings.Contains(before, "workflow.cancel") {
		t.Fatal(before)
	}
	if err := b.finishWorkflow(ctx, runFlowStep(ctx, b.app.Index, job, now), now); err != nil {
		t.Fatal(err)
	}
	if after := observe.Query(ctx, req); before != after || strings.Contains(after, "workflow.baseline") {
		t.Fatal("stale worker changed trace", after)
	}
}
