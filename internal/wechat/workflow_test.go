package wechat

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"personal-agent/internal/postgres"
	"personal-agent/internal/workflow"
)

func flowInput(t *testing.T, b *bot, id int, line string, now time.Time) {
	t.Helper()
	m := inbound(t)
	m.ID = json.RawMessage(fmt.Sprint(id))
	m.Items[0].Text.Text = line
	if err := b.acceptAt(t.Context(), m, now); err != nil {
		t.Fatal(err)
	}
}

func flowStep(t *testing.T, b *bot, now time.Time) flowReply {
	t.Helper()
	job, err := b.claimWorkflow(t.Context(), now)
	if err != nil || job.claim.ID == "" {
		t.Fatal("no claim", err, b.Workflows)
	}
	v := runFlowStep(t.Context(), b.app.Index, job, now)
	if err = b.finishWorkflow(t.Context(), v, now); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestFlowReviewPersistsAcrossSteps(t *testing.T) {
	ctx := t.Context()
	b := fixture(t)
	b.Project = "demo"
	at := time.Now()
	line := "/task review 25m 茶会"
	flowInput(t, b, 1, line, at)
	b = restart(t, b)
	flowInput(t, b, 1, line, at)
	if len(b.Workflows) != 1 || len(b.Pending) != 1 {
		t.Fatal("redelivery")
	}
	id := b.Workflows[0].ID
	first := flowStep(t, b, at)
	b = restart(t, b)
	if err := b.finishWorkflow(ctx, first, at); err != nil || len(b.Pending) != 2 {
		t.Fatal("duplicate completion")
	}
	if !strings.Contains(b.Pending[1].Text, "蓝色") || b.Pending[1].Review == nil {
		t.Fatal("missing materials")
	}
	if b.Workflows[0].Due(at.Add(24 * time.Minute)) {
		t.Fatal("too early")
	}
	flowInput(t, b, 2, "/task pause "+id, at.Add(time.Minute))
	b = restart(t, b)
	now := at.Add(28 * time.Minute)
	if b.Workflows[0].Due(now) {
		t.Fatal("paused task ran")
	}
	flowInput(t, b, 3, "/task resume "+id, now)
	v := flowStep(t, b, now)
	if !strings.Contains(v.text, "闭卷") && !strings.Contains(v.text, "合上") || strings.Contains(v.text, "蓝色") {
		t.Fatal("prompt exposed answer")
	}
	b = restart(t, b)
	v = flowStep(t, b, now.Add(2*time.Minute))
	if !strings.Contains(v.text, "蓝色") || b.Workflows[0].Status != workflow.Completed {
		t.Fatal("missing verification")
	}
	raw, _ := json.Marshal(b.Workflows)
	if strings.Contains(string(raw), "蓝色") || strings.Contains(string(raw), "茶会.md") {
		t.Fatal("private snippet in checkpoint")
	}
	if len(b.Tasks) != 0 || len(b.Plans) != 0 || len(b.Jobs) != 0 {
		t.Fatal("unrequested side effects")
	}
}

func TestFlowWatchAndOutbox(t *testing.T) {
	b := fixture(t)
	b.Project = "demo"
	b.app.Index.File = filepath.Join(t.TempDir(), "notes.ndjson")
	write := func(text string, revoked bool) {
		t.Helper()
		row := fmt.Sprintf(`{"id":"x","project":"demo","title":"茶会","text":"%s","path":"hidden.md","revoked":%t}
{"id":"y","project":"other","title":"茶会","text":"other-private","path":"other.md"}`, text, revoked)
		if err := os.WriteFile(b.app.Index.File, []byte(row), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("first", false)
	at := time.Now()
	flowInput(t, b, 1, "/task watch 5m 24h 茶会", at)
	flowStep(t, b, at)
	flowStep(t, b, at.Add(5*time.Minute))
	b = restart(t, b)
	if len(b.Pending) != 2 || b.Workflows[0].Status != workflow.Active {
		t.Fatal("sent unchanged alert")
	}
	write("updated", false)
	v := flowStep(t, b, at.Add(10*time.Minute))
	if len(v.refs) != 1 || v.refs[0].ID != "x" || len(b.Pending) != 3 || b.Workflows[0].Status != workflow.Completed {
		t.Fatal("no change detected", v)
	}
	write("updated", true)
	b.checkReview(&b.Pending[2], at.Add(10*time.Minute))
	if b.Pending[2].Text != staleReview {
		t.Fatal("revoked result escaped")
	}
}

func TestFlowScopeRollbackCancelAndCrash(t *testing.T) {
	ctx := t.Context()
	b := fixture(t)
	b.Project = "demo"
	now := time.Now()
	for i, line := range []string{"/task watch 0s 1d x", "/task watch 5m 2m x", "/task review 1m", "/task review 25m ?", "/task shell echo test"} {
		flowInput(t, b, i+1, line, now)
	}
	if len(b.Workflows) > 0 {
		t.Fatal("invalid commands accepted")
	}
	flowInput(t, b, 7, "/task review 5m 茶会", now)
	id := b.Workflows[0].ID
	b.Project = "other"
	flowInput(t, b, 8, "/task cancel "+id, now)
	if b.Workflows[0].Status != workflow.Active || strings.Contains(b.Pending[len(b.Pending)-1].Text, "茶会") {
		t.Fatal("scope")
	}
	b.Project = "demo"
	file := b.file
	b.file = filepath.Join(t.TempDir(), "missing", "state.json")
	if job, err := b.claimWorkflow(ctx, now); err == nil || job.claim.ID != "" || b.Workflows[0].Steps[0].Attempts != 0 {
		t.Fatal("uncommitted claim escaped")
	}
	b.file = file
	job, err := b.claimWorkflow(ctx, now)
	if err != nil || job.claim.ID == "" {
		t.Fatal(err)
	}
	b = restart(t, b)
	now = now.Add(workflow.Lease)
	if next, err := b.claimWorkflow(ctx, now); err != nil || next.claim.ID != "" {
		t.Fatal("no backoff")
	}
	now = now.Add(5 * time.Second)
	second, err := b.claimWorkflow(ctx, now)
	if err != nil || second.claim.Token == job.claim.Token || second.claim.ID == "" {
		t.Fatal("lost task")
	}
	n := len(b.Pending)
	if err := b.finishWorkflow(ctx, runFlowStep(ctx, b.app.Index, job, now), now); err != nil || len(b.Pending) != n {
		t.Fatal("old result accepted")
	}
	flowInput(t, b, 9, "/task cancel "+id, now)
	if err := b.finishWorkflow(ctx, runFlowStep(ctx, b.app.Index, second, now), now); err != nil || b.Workflows[0].Status != workflow.Cancelled || len(b.Pending) != n+1 {
		t.Fatal("cancel ignored")
	}
}

func TestFlowAsyncWorkers(t *testing.T) {
	b := fixture(t)
	b.Project = "demo"
	now := time.Now()
	for i := 1; i <= 3; i++ {
		flowInput(t, b, i, "/task review 5m 茶会", now)
	}
	w := newFlowWorkers()
	ctx := t.Context()
	for i := 0; i < 3; i++ {
		if err := w.advance(ctx, b, now); err != nil {
			t.Fatal(err)
		}
		if len(w.live) > 2 {
			t.Fatal("concurrency bound")
		}
		select {
		case v := <-w.done:
			w.stop(v.claim)
			if err := b.finishWorkflow(ctx, v, now); err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("no worker response")
		}
	}
	if len(w.live) != 0 || len(b.Pending) != 6 {
		t.Fatal("unfinished work")
	}
}

func TestFlowFailureRetryAndExpiry(t *testing.T) {
	b := fixture(t)
	b.Project = "demo"
	now := time.Now()
	flowInput(t, b, 1, "/task review 5m 茶会", now)
	id := b.Workflows[0].ID
	flowStep(t, b, now)
	index := b.app.Index.File
	b.app.Index.File = filepath.Join(t.TempDir(), "unavailable")
	now = now.Add(5 * time.Minute)
	for _, gap := range []time.Duration{0, 5 * time.Second, 10 * time.Second} {
		now = now.Add(gap)
		flowStep(t, b, now)
	}
	b = restart(t, b)
	if b.Workflows[0].Status != workflow.Failed || !strings.Contains(b.Pending[len(b.Pending)-1].Text, "/task retry") {
		t.Fatal("no failure notification")
	}
	b.app.Index.File = index
	flowInput(t, b, 2, "/task retry "+id, now)
	flowStep(t, b, now)
	if r := b.Workflows[0]; r.Steps[0].Attempts != 1 || r.Steps[1].Attempts != 4 || r.Status != workflow.Active {
		t.Fatal("retried wrong step")
	}
	flowInput(t, b, 3, "/task cancel "+id, now)
	for _, d := range b.Pending {
		if d.WorkflowID == id {
			t.Fatal("unsent progress after cancellation")
		}
	}
	flowInput(t, b, 4, "/task watch 1m 1h 茶会", now)
	flowStep(t, b, now)
	for i := 0; i < 2; i++ {
		job, err := b.claimWorkflow(t.Context(), now.Add(time.Hour))
		if job.claim.ID != "" || err != nil {
			t.Fatal("expired task executed")
		}
	}
	if r := b.Workflows[1]; r.Status != workflow.Expired || !strings.Contains(b.Pending[len(b.Pending)-1].Text, "截止") {
		t.Fatal("deadline not enforced")
	}
}

func TestWorkflowPostgres(t *testing.T) {
	ctx := t.Context()
	db, err := postgres.Open(ctx, learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	index := filepath.Join(t.TempDir(), "workflow.ndjson")
	if err := os.WriteFile(index, []byte(`{"id":"tea","project":"demo","title":"茶会","text":"示例内容","path":"demo.md"}`), 0600); err != nil {
		t.Fatal(err)
	}
	open := func() *bot {
		b := fixture(t)
		b.Project = "demo"
		b.app.Index.File = index
		b.app.Session.ID = "flow-integration"
		if err := b.startLearning(ctx, db); err != nil {
			t.Fatal(err)
		}
		return b
	}
	b := open()
	now := time.Now()
	flowInput(t, b, 1, "/task review 5m 茶会", now)
	if len(b.Workflows) != 1 {
		t.Fatal("not created")
	}
	b.Seen = nil
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	b = open()
	flowInput(t, b, 1, "/task review 5m 茶会", now)
	if len(b.Workflows) != 1 || len(b.Pending) != 1 {
		t.Fatal("missing durable receipt")
	}
	workers := []*bot{open(), open()}
	var wg sync.WaitGroup
	claimed := make(chan flowJob, 2)
	for _, worker := range workers {
		wg.Go(func() {
			job, e := worker.claimWorkflow(ctx, now)
			if e != nil {
				t.Error(e)
			}
			if job.claim.ID != "" {
				claimed <- job
			}
		})
	}
	wg.Wait()
	if len(claimed) != 1 {
		t.Fatal("expected one durable claim", len(claimed))
	}
	job := <-claimed
	result := runFlowStep(ctx, b.app.Index, job, now)
	for _, worker := range workers {
		wg.Go(func() {
			if e := worker.finishWorkflow(ctx, result, now); e != nil {
				t.Error(e)
			}
		})
	}
	wg.Wait()
	b = open()
	if len(b.Pending) != 2 || b.Workflows[0].Steps[0].Attempts != 1 || b.Workflows[0].Steps[0].Finished.IsZero() {
		t.Fatal("duplicate result")
	}
	flowStep(t, b, now.Add(5*time.Minute))
	b = open()
	flowStep(t, b, now.Add(7*time.Minute))
	if open().Workflows[0].Status != workflow.Completed {
		t.Fatal("did not resume")
	}
}
