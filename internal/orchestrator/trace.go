package orchestrator

import (
	"context"
	"errors"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/reviewrag"
)

var (
	errScope = errors.New("教练读取范围异常")
	errStale = errors.New("笔记版本已变化")
)

// TraceStep contains no prompts, answers, snippets or raw errors. The host
// binds an entire trace to a request ID and an authenticated project.
type TraceStep struct {
	Name, Outcome string
	Duration      time.Duration
	Evidence      []string
}

func TraceOutcome(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, chat.Busy):
		return "busy"
	case errors.Is(err, chat.NotReady):
		return "not_ready"
	case errors.Is(err, chat.Offline):
		return "offline"
	case errors.Is(err, errScope):
		return "scope_mismatch"
	case errors.Is(err, errStale):
		return "stale"
	default:
		return "unavailable"
	}
}

// NoteTrace splits the measured end-to-end duration between the first
// lookup and the optional second lookup, including its final reranking.
func NoteTrace(step TraceStep, result reviewrag.Result) []TraceStep {
	if step.Outcome == "ok" {
		if len(result.Revisions) == 0 {
			step.Outcome = "empty"
		}
		for _, revision := range result.Revisions {
			step.Evidence = append(step.Evidence, revision.ID)
		}
	}
	if !result.Retried {
		return []TraceStep{step}
	}
	first := TraceStep{Name: "notes", Outcome: "empty", Duration: min(step.Duration, result.FirstDuration)}
	if len(result.FirstEvidence) > 0 {
		first.Outcome, first.Evidence = "partial", result.FirstEvidence
	}
	step.Name = "notes_retry"
	step.Duration -= first.Duration
	return []TraceStep{first, step}
}

func (o observed[T]) trace(name string) TraceStep {
	outcome := TraceOutcome(o.err)
	if !o.invoked && o.err == nil {
		outcome = "skipped"
	}
	return TraceStep{Name: name, Outcome: outcome, Duration: o.duration}
}
