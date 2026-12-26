package wechat

import (
	"context"
	"strconv"
	"strings"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/diagnosis"
	"personal-agent/internal/learning"
	"personal-agent/internal/orchestrator"
	"personal-agent/internal/postgres"
	"personal-agent/internal/reviewrag"
)

const coachHelp = "用法 /coach 分钟，查看归因与两套安排。支持 10–120 分钟，加 recap 查看近两周回顾，或用 fixed、single、multi 指定编排模式。发 /coach review 查看试用、采纳和复测。"

func isCoach(line string) bool {
	fields := strings.Fields(line)
	return len(fields) > 0 && fields[0] == "/coach"
}

func parseCoach(line string) (int, orchestrator.Mode, bool) {
	args := strings.Fields(line)
	var mode orchestrator.Mode
	if len(args) < 2 || len(args) > 3 || args[0] != "/coach" {
		return 0, mode, false
	}
	if len(args) == 3 && args[2] != "recap" {
		mode = orchestrator.Mode(args[2])
		if !mode.Valid() {
			return 0, mode, false
		}
	}
	n, err := strconv.Atoi(args[1])
	return n, mode, err == nil && n >= diagnosis.MinMinutes && n <= diagnosis.MaxMinutes
}

func (b *bot) coachEngine(db *postgres.Store) *orchestrator.Engine {
	var plan orchestrator.Planner
	if model, ok := b.app.Session.Model.(chat.Bridge); ok {
		plan = orchestrator.ModelPlanner{Model: model}
	}
	return orchestrator.New(db, orchestrator.IndexFinder{Engine: reviewrag.Engine{Index: b.app.Index, Scorer: db}}, plan)
}

func (b *bot) coach(ctx context.Context, line string, now time.Time) (string, *reviewCitationGuard, *coachProposal) {
	minutes, mode, ok := parseCoach(line)
	if !ok {
		return coachHelp, nil, nil
	}
	epoch := b.CoachSettings[b.Project].Epoch
	guard := &reviewCitationGuard{Project: b.Project, CoachEpoch: &epoch, ObservedAt: now}
	if b.studyCoach == nil {
		guard.Steps = []orchestrator.TraceStep{{Name: "progress", Outcome: "not_configured"}}
		guard.Recommend = true
		return "学习教练需要 PostgreSQL 学习仓储。", guard, nil
	}
	scope := learning.Scope{Owner: b.app.Session.ID, Project: b.Project}
	if mode == "" {
		text, proposal := b.diagnose(ctx, scope, minutes, now, guard, len(strings.Fields(line)) == 3)
		return text, guard, proposal
	}
	started := time.Now()
	if b.qualityEnabled {
		ready := b.evaluationReady(ctx, b.Project, now)
		guard.Steps = []orchestrator.TraceStep{{Name: "quality", Outcome: "ok", Duration: time.Since(started)}}
		if !ready {
			guard.Steps[0].Outcome = "blocked"
			return evaluationHeld, guard, nil
		}
	}
	res, err := b.studyCoach.Run(ctx, orchestrator.Request{Scope: scope, At: now, Minutes: minutes, Mode: mode})
	guard.Steps = append(guard.Steps, res.Trace...)
	if err != nil {
		guard.Steps = append(guard.Steps, orchestrator.TraceStep{Name: "coach", Outcome: orchestrator.TraceOutcome(err), Duration: time.Since(started)})
		return "学习教练暂时无法完成本次查询，请稍后重试。", guard, nil
	}
	guard.Sources = res.Revisions()
	guard.Evaluation = b.qualityEnabled
	guard.Recommend = res.Fallback
	return res.Display(), guard, nil
}

// coachEarlyRoutes handles the /coach subcommands that must run before the
// seen mark: "review" joins the quiz family, and interactive choices/skips
// join the learning decision commands when a repository is attached.
func coachEarlyRoutes() []routeHandler {
	return []routeHandler{func(r *routeRequest) (bool, error) {
		if r.cmd != "/coach" {
			return false, nil
		}
		if len(r.fields) >= 2 && r.fields[1] == "review" {
			return true, r.b.quizCommand(r.ctx, r.id, r.key, r.line, r.in.Token, r.now)
		}
		if r.b.db != nil && (isCoachChoice(r.line) || isCoachSkip(r.line)) {
			return true, r.b.applyLearning(r.ctx, r.id, r.key, r.line, r.in.Token, r.now, messageSourceTime(r.in.CreatedMS, r.now))
		}
		return false, nil
	}}
}

// coachGateRoutes answers invalid, disabled or congested coach requests
// before they can become jobs or synchronous coach runs.
func coachGateRoutes() []routeHandler {
	return []routeHandler{func(r *routeRequest) (bool, error) {
		b := r.b
		if !isCoach(r.line) {
			return false, nil
		}
		if _, _, ok := parseCoach(r.line); !ok {
			b.queue(coachHelp, r.in.Token)
			return true, b.save()
		}
		if b.CoachSettings[b.Project].Disabled {
			b.queueGuarded("教练已关闭，使用原推荐。\n"+b.recommend(r.now), r.in.Token, &reviewCitationGuard{Project: b.Project})
			return true, b.save()
		}
		if b.cloud != nil {
			waiting := 0
			for _, j := range b.Jobs {
				if isCoach(j.Line) {
					waiting++
				}
			}
			if waiting >= 3 {
				b.queue("学习教练已有 3 个请求，请等当前结果。", r.in.Token)
				return true, b.save()
			}
		}
		return false, nil
	}}
}

// coachTailRoutes runs the coach synchronously; in cloud mode coach lines are
// enqueued as jobs earlier, so this only fires for local deployments.
func coachTailRoutes() []routeHandler {
	return []routeHandler{func(r *routeRequest) (bool, error) {
		if !isCoach(r.line) {
			return false, nil
		}
		reply, guard, proposal := r.b.coach(r.ctx, r.line, r.now)
		r.b.queueCoach(reply, r.in.Token, guard, proposal, r.now)
		return true, r.b.save()
	}}
}
