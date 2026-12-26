package wechat

import (
	"context"
	"strings"
	"time"

	"personal-agent/internal/observe"
	"personal-agent/internal/workflow"
)

// A checkpoint contains only bounded timing and usage metadata. Carry it with
// the outbox so delivery retries survive a restart without retaining a context.
func checkpoint(ctx context.Context) *observe.Record {
	if ctx == nil || !observe.Active(ctx) {
		return nil
	}
	v := observe.Snapshot(ctx, 200)
	return &v
}

func enqueueTrace(ctx context.Context) *observe.Record {
	v := checkpoint(ctx)
	if v == nil {
		return nil
	}
	observe.Step(ctx, "enqueue", v.Start, nil, 0)
	return checkpoint(ctx)
}

func dequeue(ctx context.Context, source string, v *observe.Record, created time.Time) context.Context {
	if v != nil {
		ctx = observe.Resume(ctx, *v)
		created = v.Start.Add(time.Duration(v.Duration) * time.Microsecond)
	}
	if created.IsZero() {
		created = time.Now()
	}
	ctx = observe.Start(ctx, source, "", created)
	observe.Step(ctx, "queue", created, nil, 0)
	return ctx
}

func (b *bot) traceReply(ctx context.Context, first int, err error) {
	v := checkpoint(ctx)
	if v == nil {
		return
	}
	if err != nil || first >= len(b.Pending) {
		observe.End(ctx, err)
		return
	}
	b.attachTrace(first, v)
	observe.Save(ctx, 0)
}

func (b *bot) attachTrace(first int, v *observe.Record) {
	if v == nil {
		return
	}
	b.Pending[first].Trace = v
	for i := first + 1; i < len(b.Pending); i++ {
		b.Pending[i].TraceID = v.ID
		b.Pending[i].Trace = nil
	}
}

func (b *bot) traceCommand(ctx context.Context, in incoming, id, line string, now time.Time) error {
	if strings.Fields(line)[0] == "/trace" {
		b.markSeen(id, in.Token)
		b.queue(observe.Query(ctx, strings.TrimPrefix(line, "/trace")), in.Token)
		return b.save()
	}
	if !observe.Enabled(ctx) {
		return b.routeMessage(ctx, in, id, line, now)
	}
	before := time.Now()
	ctx = observe.Start(ctx, b.traceSource(), "", before)
	// Some commands can also remove old pending messages.
	old := make(map[string]bool, len(b.Pending))
	for _, d := range b.Pending {
		old[d.ID] = true
	}
	jobs, google := len(b.Jobs), len(b.GoogleJobs)
	b.inboundTrace = ctx
	defer func() { b.inboundTrace = nil }()
	err := b.routeMessage(ctx, in, id, line, now)
	if err == nil && (len(b.Jobs) > jobs || len(b.GoogleJobs) > google) {
		return nil // the worker will continue this trace
	}
	stage := "command"
	switch strings.Fields(line)[0] {
	case "/tools", "/tool", "/remind", "/daily", "/cancel", "/reminders":
		stage = "tool"
	case "/approve", "/reject":
		stage = "approval"
	case "/task":
		stage = "workflow"
	case "/plan":
		stage = "plan"
	}
	observe.Step(ctx, stage, before, err, 0)
	i := 0
	for i < len(b.Pending) && old[b.Pending[i].ID] {
		i++
	}
	if err == nil && i < len(b.Pending) && b.Pending[i].Trace != nil && b.Pending[i].Trace.Source == "workflow" {
		return nil // creation checkpoint already persisted with the workflow
	}
	b.traceReply(ctx, i, err)
	return err
}

func (b *bot) traceDelivery(ctx context.Context, d *delivery, start time.Time, err error, retry bool) {
	if d.Trace == nil || !observe.Enabled(ctx) {
		return
	}
	if d.Trace.Source == "workflow" {
		b.workflowDelivery(ctx, d, start, err, retry)
		return
	}
	ctx = observe.Resume(ctx, *d.Trace)
	observe.Step(ctx, "delivery", start, err, 0)
	if retry {
		d.Trace = checkpoint(ctx)
		observe.Save(ctx, 0)
		return
	}
	if len(b.Pending) > 1 && b.Pending[1].TraceID == d.Trace.ID {
		if err != nil {
			observe.Fail(ctx)
		}
		b.Pending[1].Trace = checkpoint(ctx)
		observe.Save(ctx, 0)
		return
	}
	observe.End(ctx, err)
}

// workflowMark is pure until changeWorkflow commits. Always resume the last
// locked snapshot, never the worker's copy taken before a delivery or retry.
func workflowMark(ctx context.Context, r *workflow.Run, name string, start, end time.Time, err error, count int) {
	if ctx == nil || !observe.Enabled(ctx) {
		return
	}
	if r.Trace == nil {
		ctx = observe.New(ctx, "workflow", "", r.Created)
	} else {
		v := *r.Trace
		if name == "workflow.retry" {
			v.Status = 0
		}
		ctx = observe.Resume(ctx, v)
	}
	observe.Interval(ctx, name, start, end, err, count)
	// A transient failure schedules a retry, distinct from a user-issued retry.
	// Record only the transition that scheduled it, never a repeated delivery.
	if n := len(r.Events); n > 0 && err != nil {
		event := r.Events[n-1]
		if event.Kind == "retry" && event.Step > 0 && event.Code != "" {
			observe.Interval(ctx, "workflow.backoff", event.At, event.At, nil, event.Attempt)
		}
	}
	if r.Status == workflow.Failed || r.Status == workflow.Expired {
		observe.Fail(ctx)
	}
	r.Trace = checkpoint(ctx)
}

func (b *bot) workflowDelivery(ctx context.Context, d *delivery, start time.Time, err error, retry bool) {
	v := d.Trace
	var run *workflow.Run
	for i := range b.Workflows {
		r := &b.Workflows[i]
		if r.Trace != nil && r.Trace.ID == v.ID {
			run, v = r, r.Trace
			break
		}
	}
	ctx = observe.Resume(ctx, *v)
	observe.Step(ctx, "delivery", start, err, 0)
	if err != nil && !retry {
		observe.Fail(ctx)
	}
	next := checkpoint(ctx)
	if run != nil {
		run.Trace = next
	}
	// A previous acknowledgment may be delivered after later steps are queued.
	// Carry forward the latest snapshot even if history is pruned mid-delivery.
	more := false
	for i := range b.Pending {
		part := &b.Pending[i]
		if part.TraceID == v.ID || (part.Trace != nil && part.Trace.ID == v.ID) {
			part.Trace = next
			more = more || part != d
		}
	}
	if retry || more || (run != nil && (run.Status == workflow.Active || run.Status == workflow.Paused)) {
		observe.Save(ctx, 0)
		return
	}
	observe.End(ctx, err)
}
