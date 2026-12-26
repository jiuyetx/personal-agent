package chat

import (
	"context"
	"encoding/json"
	"os"
	"strings"

	"personal-agent/internal/observe"
)

func (r Request) Reason() string {
	stage := r.Stage
	if r.PlanMemory || r.PlanSearch {
		stage = "rewrite"
	}
	return observe.Decide(stage, r.Question, len(r.History)+len(r.Sources)+len(r.Memories) > 0 || r.Summary != "")
}

// Model selection stays with the operator. Model input never contains a
// configurable upstream address, command line or tool chosen by the client.
func (Codex) Complete(ctx context.Context, r Request) (string, error) {
	raw, _ := json.Marshal(r)
	reason := r.Reason()
	fast := strings.TrimSpace(os.Getenv("PA_CODEX_FAST_MODEL"))
	if fast != "" && observe.Fast(reason) {
		text, e := observe.Invoke(ctx, "codex_fast", reason, len(raw), false, func(sub context.Context) (string, error) { return runCodex(sub, r, fast) })
		if e == nil || ctx.Err() != nil || e == observe.ErrBudget {
			return text, e
		}
	}
	return observe.Invoke(ctx, "codex", reason, len(raw), fast != "" && observe.Fast(reason), func(sub context.Context) (string, error) { return runCodex(sub, r, "") })
}

func (b Bridge) Complete(ctx context.Context, r Request) (string, error) {
	// Only the visible answer stage streams; planning and structured stages
	// keep the one-shot path even when a delta sink is attached.
	if r.Stage == "" && !r.PlanSearch && !r.PlanMemory && deltaSink(ctx) != nil {
		r.Stream = true
	}
	raw, e := json.Marshal(r)
	if e != nil {
		return "", e
	}
	retry := false
	call := func(primary bool) (string, error) {
		return observe.Invoke(ctx, "primary", r.Reason(), len(raw), primary, func(sub context.Context) (string, error) {
			return b.request(sub, r, raw, primary, &retry)
		})
	}
	text, err := call(false)
	if retry && ctx.Err() == nil && err != observe.ErrBudget {
		return call(true)
	}
	return text, err
}
