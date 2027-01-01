// Package observe records only fixed labels, counters and timings. Never attach
// free text, provider payloads, identifiers from callers, or raw errors.
package observe

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	"personal-agent/internal/modeltrace"
	"personal-agent/internal/policy"
)

type Span struct {
	Stage    string `json:"stage"`
	Offset   int64  `json:"offset_us"`
	Duration int64  `json:"duration_us"`
	OK       bool   `json:"ok"`
	Count    int    `json:"count,omitempty"`
}

type Call struct {
	Path         *modeltrace.Path `json:"model_path,omitempty"`
	Tier         string           `json:"tier"`
	Reason       string           `json:"reason"`
	Offset       int64            `json:"offset_us"`
	Duration     int64            `json:"duration_us"`
	TTFT         int64            `json:"ttft_us,omitempty"`
	Queue        int64            `json:"queue_us,omitempty"`
	LoadUS       int64            `json:"load_us,omitempty"`
	PromptEvalUS int64            `json:"prompt_eval_us,omitempty"`
	EvalUS       int64            `json:"eval_us,omitempty"`
	Input        int              `json:"input_tokens"`
	Output       int              `json:"output_tokens"`
	Estimated    bool             `json:"estimated"`
	Cost         *float64         `json:"cost_cny,omitempty"`
	OK           bool             `json:"ok"`
	Failure      string           `json:"failure,omitempty"`
	Fallback     bool             `json:"fallback,omitempty"`
}

type Decision struct {
	policy.Decision
	Offset int64 `json:"offset_us"`
}

type Record struct {
	Decisions []Decision `json:"policy_decisions,omitempty"`
	ID        string     `json:"trace_id"`
	Source    string     `json:"source"`
	Start     time.Time  `json:"start"`
	Duration  int64      `json:"duration_us"`
	Status    int        `json:"status"`
	Spans     []Span     `json:"spans"`
	Calls     []Call     `json:"model_calls,omitempty"`
}

type recorder struct {
	sync.Mutex
	Record
	started int
	failed  bool
}

type key struct{}

func ID() string { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func Valid(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, e := hex.DecodeString(id)
	return e == nil && strings.ToLower(id) == id
}

func current(ctx context.Context) *recorder { r, _ := ctx.Value(key{}).(*recorder); return r }
func Active(ctx context.Context) bool       { return current(ctx) != nil }
func New(ctx context.Context, source, id string, start time.Time) context.Context {
	if !Valid(id) {
		id = ID()
	}
	switch source {
	case "cli", "wechat", "google", "web", "workflow":
	default:
		source = "agent"
	}
	if start.IsZero() || start.After(time.Now()) {
		start = time.Now()
	}
	r := &recorder{Record: Record{ID: id, Source: source, Start: start.UTC()}}
	ctx = context.WithValue(ctx, key{}, r)
	return policy.WithRecorder(ctx, func(d policy.Decision) {
		if !policy.ValidRecord(d) {
			return
		}
		r.Lock()
		defer r.Unlock()
		if len(r.Decisions) == 32 {
			r.Decisions = r.Decisions[1:]
		}
		r.Decisions = append(r.Decisions, Decision{Decision: d, Offset: max(0, time.Since(r.Start).Microseconds()-d.Duration)})
	})
}

func TraceID(ctx context.Context) string {
	if r := current(ctx); r != nil {
		return r.ID
	}
	return ""
}

func Fail(ctx context.Context) {
	if r := current(ctx); r != nil {
		r.Lock()
		r.failed = true
		r.Unlock()
	}
}

func Snapshot(ctx context.Context, status int) Record {
	r := current(ctx)
	if r == nil {
		return Record{}
	}
	r.Lock()
	defer r.Unlock()
	v := r.Record
	v.Status = status
	if status == 200 && r.failed {
		v.Status = 500
	}
	v.Duration = max(0, time.Since(r.Start).Microseconds())
	v.Decisions = append([]Decision(nil), r.Decisions...)
	v.Spans = append([]Span(nil), r.Spans...)
	v.Calls = append([]Call(nil), r.Calls...)
	return v
}

func Step(ctx context.Context, name string, start time.Time, err error, n int) {
	Interval(ctx, name, start, time.Now(), err, n)
}

// Interval records a completed worker interval independently of its later commit.
func Interval(ctx context.Context, name string, start, end time.Time, err error, n int) {
	r := current(ctx)
	if r == nil {
		return
	}
	name = stageLabel(name)
	r.Lock()
	defer r.Unlock()
	// A watch can poll for weeks. Keep the creation and recent steps, including
	// the final delivery, even after exceeding the checkpoint limit.
	if r.Source == "workflow" && len(r.Spans) == 96 {
		r.Spans = append(r.Spans[:1], r.Spans[2:]...)
	}
	if len(r.Spans) < 96 {
		r.Spans = append(r.Spans, Span{name, max(0, start.Sub(r.Start).Microseconds()), max(0, end.Sub(start).Microseconds()), err == nil, max(0, n)})
	}
}

func stageLabel(name string) string {
	switch name {
	case "workflow.wait", "workflow.select", "workflow.recall", "workflow.verify", "workflow.baseline", "workflow.compare",
		"workflow.backoff", "workflow.expire", "workflow.timeout", "workflow.pause", "workflow.resume", "workflow.retry", "workflow.cancel":
		return name
	case "google.verify", "google.reconcile", "google.compensate", "google.execute":
		return name
	case "command", "enqueue", "queue", "delivery", "history", "summary", "memory", "commit", "search_notes", "search_memory", "knowledge", "vector", "citations", "model", "coach.progress", "coach.quiz", "coach.notes", "workflow", "google", "tool", "plan", "approval", "embedding", "episode", "gate", "store", "google.api", "google.oauth", "google.sync":
		return name
	default:
		return "other"
	}
}

func Measure[T any](ctx context.Context, name string, fn func() (T, error)) (T, error) {
	t := time.Now()
	v, e := fn()
	Step(ctx, name, t, e, 0)
	return v, e
}
