package wechat

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"personal-agent/internal/orchestrator"
	"personal-agent/internal/planner"
)

const coachDisabled = "学习教练已关闭或设置已变化。可发 /recommend 获取原推荐，发 /coach on 开启教练。"

type coachSetting struct {
	Disabled bool
	Epoch    uint64
}

// An off/on cycle must not revive a queued recommendation from before the
// switch. The zero value keeps old sessions enabled.
func (b *bot) coachEpochValid(project string, epoch uint64) bool {
	s := b.CoachSettings[project]
	return !s.Disabled && s.Epoch == epoch
}

func (b *bot) coachControl(command string) (string, bool) {
	s := b.CoachSettings[b.Project]
	switch command {
	case "stats":
		return b.coachStats(), true
	case "trace":
		return b.latestCoachTrace(), true
	case "on", "off":
		if off := command == "off"; off != s.Disabled {
			s.Disabled = off
			s.Epoch++
			if b.CoachSettings == nil {
				b.CoachSettings = make(map[string]coachSetting)
			}
			b.CoachSettings[b.Project] = s
			delete(b.CoachProposals, b.Project)
		}
	case "status":
	default:
		return "", false
	}
	if s.Disabled {
		return "当前项目的学习教练已关闭。新请求使用 /recommend，已确认计划和复测保留。发 /coach on 恢复。", true
	}
	return "当前项目的学习教练已开启。发 /coach 45 生成草稿，发 /coach off 返回原推荐。", true
}

// A plan ID identifies one immutable preview. Bind all draft fields (including
// the reminder, practice and note revisions) to the version seen by the owner.
func approvalVersion(r planner.Run) string {
	r.ApprovalVersion = ""
	encoded, err := json.Marshal(r)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(encoded))
}

type coachTrace struct {
	RunID string
	At    time.Time
	Steps []orchestrator.TraceStep
}

// The RabbitMQ worker has no plan snapshot. Compute the existing /recommend
// on the state-owning goroutine, after checking the request still belongs
// to this project and switch generation. It is an alternative, not an extra
// activity in the time budget.
func (b *bot) withCoachFallback(text string, g *reviewCitationGuard, at time.Time) string {
	if g == nil || !g.Recommend || g.CoachEpoch == nil || g.Project != b.Project || !b.coachEpochValid(g.Project, *g.CoachEpoch) {
		return text
	}
	start := time.Now()
	open, done := b.learning(at)
	recommendation := recommendFromTasks(open, done)
	step := orchestrator.TraceStep{Name: "recommend", Duration: time.Since(start), Outcome: "ok"}
	switch {
	case len(open) > 0:
		step.Evidence = []string{open[0].Ref.Plan}
	case len(done) > 0:
		step.Evidence = []string{done[0].Ref.Plan}
	default:
		step.Outcome = "empty"
	}
	g.Steps = append(g.Steps, step)
	return text + "\n原推荐 /recommend（备选，不追加时长）\n" + recommendation
}

// Keep only the latest run in each authenticated project's state. No
// requests, note excerpts, quiz answers or provider error messages are kept.
func (b *bot) recordCoachTrace(g *reviewCitationGuard, proposal *coachProposal, at time.Time, reply delivery, checked time.Duration) {
	if g == nil || g.CoachEpoch == nil || len(g.Steps) == 0 {
		return
	}
	steps := g.Steps
	g.Steps = nil
	if g.Project != b.Project || !b.coachEpochValid(g.Project, *g.CoachEpoch) {
		return
	}
	if reply.Review == nil {
		outcome := "stale"
		if reply.Text == evaluationHeld {
			outcome = "blocked"
		}
		steps = append(steps, orchestrator.TraceStep{Name: "delivery_check", Outcome: outcome, Duration: checked})
	}
	if !g.ObservedAt.IsZero() {
		at = g.ObservedAt
	}
	id := planner.NewRun(g.Project, at).ID
	if proposal != nil {
		id = proposal.Options[0].ID
	}
	if b.CoachTraces == nil {
		b.CoachTraces = make(map[string]coachTrace)
	}
	b.CoachTraces[g.Project] = coachTrace{RunID: id, At: at, Steps: steps}
}

func (b *bot) latestCoachTrace() string {
	trace, ok := b.CoachTraces[b.Project]
	if !ok {
		return "当前项目暂无教练运行记录。"
	}
	var out strings.Builder
	fmt.Fprintf(&out, "最近一次教练运行 · %s · %s · %s", digestScope(b.Project), trace.RunID, trace.At.In(china).Format("01-02 15:04"))
	for _, step := range trace.Steps {
		fmt.Fprintf(&out, "\n%s · %s · %.1f ms", step.Name, step.Outcome, float64(step.Duration)/float64(time.Millisecond))
		if len(step.Evidence) > 0 {
			fmt.Fprintf(&out, " · 证据 %d 项", len(step.Evidence))
		}
	}
	return out.String()
}

// coachControlRoutes answers two-field /coach control commands (on, off,
// stats, trace, ...) after the seen mark.
func coachControlRoutes() []routeHandler {
	return []routeHandler{func(r *routeRequest) (bool, error) {
		if r.cmd != "/coach" || len(r.fields) != 2 {
			return false, nil
		}
		reply, handled := r.b.coachControl(r.fields[1])
		if !handled {
			return false, nil
		}
		r.b.queueGuarded(reply, r.in.Token, &reviewCitationGuard{Project: r.b.Project})
		return true, r.b.save()
	}}
}
