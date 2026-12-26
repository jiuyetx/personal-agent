// Package policy evaluates server-owned tool metadata against an authenticated
// subject and the current resource grant. No user payload belongs in Request.
package policy

import (
	"context"
	"maps"
	"strings"
	"time"
)

type Channel string
type Risk string
type Mode string
type Effect string

const (
	Personal Channel = "personal"
	Web      Channel = "web"

	Read    Risk = "read"
	Write   Risk = "personal"
	Confirm Risk = "confirm"

	On  Mode = "on"
	Ask Mode = "ask"
	Off Mode = "off"

	Allow           Effect = "allow"
	Deny            Effect = "deny"
	RequireApproval Effect = "require_approval"
)

// Subject and Owner come from the host and resource respectively. Explicit
// means an original authenticated command, never model-generated arguments.
// Approved is set only after revalidating a bound, single-use approval.
type Request struct {
	Channel              Channel
	Subject, Owner, Tool string
	Risk                 Risk
	Mode                 Mode
	Explicit, Approved   bool
}

// Decision deliberately omits identifiers, arguments, and results.
type Decision struct {
	Tool     string `json:"tool"`
	Effect   Effect `json:"effect"`
	Reason   string `json:"reason"`
	Duration int64  `json:"duration_us"`
}

type recorderKey struct{}

// WithRecorder attaches a request-local sink. Callers with concurrent tools
// must synchronize the sink. Evaluating a policy never performs network I/O.
func WithRecorder(ctx context.Context, f func(Decision)) context.Context {
	return context.WithValue(ctx, recorderKey{}, f)
}

// Engine's zero value knows only built-ins. Additional capabilities belong to
// one validated personal catalog, never to a web account or global registry.
type Engine struct {
	extra map[string]Risk
}

func NewPersonalCatalog(registry map[string]Risk) Engine {
	return Engine{extra: maps.Clone(registry)}
}

func webRisk(tool string) Risk {
	switch tool {
	case "chat.reply", "conversation.export", "conversation.checklist":
		return Read
	}
	return ""
}

func personalRisk(tool string) Risk {
	switch tool {
	case "learning_progress", "learning_notes", "learning_quizzes", "learning_metrics",
		"workflow.search", "reminder.list", "search_notes", "search_memory",
		"coach.progress", "coach.quiz", "coach.notes", "notes.read", "memory.list", "episode.recall", "history.read":
		return Read
	case "reminder.create", "reminder.cancel", "digest.set", "history.reset",
		"memory.save", "memory.sync", "memory.confirm", "memory.forget", "memory.merge":
		return Write
	case "reminder.move", "plan.archive", "plan.track":
		return Confirm
	}
	return googleRisk(tool)
}

func Evaluate(ctx context.Context, r Request) Decision {
	return Engine{}.Evaluate(ctx, r)
}

func (e Engine) Evaluate(ctx context.Context, r Request) Decision {
	start := time.Now()
	d := e.decide(r)
	d.Duration = time.Since(start).Microseconds()
	if ctx != nil {
		if record, _ := ctx.Value(recorderKey{}).(func(Decision)); record != nil {
			record(d)
		}
	}
	return d
}

func (e Engine) decide(r Request) Decision {
	var risk Risk
	switch r.Channel {
	case Web:
		risk = webRisk(r.Tool)
	case Personal:
		risk = personalRisk(r.Tool)
		if risk == "" && webRisk(r.Tool) == "" {
			risk = e.extra[r.Tool]
		}
	}
	d := Decision{Tool: r.Tool, Effect: Deny}
	if risk == "" {
		d.Tool = "unknown"
	}
	switch {
	case strings.TrimSpace(r.Subject) == "" || r.Subject != r.Owner:
		d.Reason = "identity"
	case risk == "":
		d.Reason = "unknown_tool"
	case r.Risk != risk || (risk != Read && risk != Write && risk != Confirm):
		d.Reason = "access"
	case r.Mode != On && r.Mode != Ask:
		d.Reason = "disabled"
	case r.Channel == Web && (!r.Explicit || (r.Tool != "chat.reply" && r.Mode != Ask)):
		d.Reason = "access"
	case r.Approved:
		d.Effect, d.Reason = Allow, "approved"
	case r.Mode == Ask || risk == Confirm || (risk == Write && !r.Explicit):
		d.Effect, d.Reason = RequireApproval, "approval_required"
	case risk == Read:
		d.Effect, d.Reason = Allow, "read"
	default:
		d.Effect, d.Reason = Allow, "explicit"
	}
	return d
}

// ValidRecord restricts deserialized queue checkpoints to known labels.
// Dynamically registered tools are intentionally not persistent trace labels.
func ValidRecord(d Decision) bool {
	if d.Duration < 0 || (personalRisk(d.Tool) == "" && webRisk(d.Tool) == "" && d.Tool != "unknown") {
		return false
	}
	switch d.Effect {
	case Deny:
		return d.Reason == "identity" || d.Reason == "unknown_tool" || d.Reason == "access" || d.Reason == "disabled"
	case RequireApproval:
		return d.Tool != "unknown" && d.Reason == "approval_required"
	case Allow:
		return d.Tool != "unknown" && (d.Reason == "approved" || d.Reason == "read" || d.Reason == "explicit")
	}
	return false
}
