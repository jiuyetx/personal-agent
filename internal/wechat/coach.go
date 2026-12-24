package wechat

import (
	"context"
	"strconv"
	"strings"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/learning"
	"personal-agent/internal/orchestrator"
	"personal-agent/internal/postgres"
	"personal-agent/internal/reviewrag"
)

const coachHelp = "用法 /coach 分钟 [fixed|single|multi]，支持 10–120 分钟，默认 multi。"

func isCoach(line string) bool {
	fields := strings.Fields(line)
	return len(fields) > 0 && fields[0] == "/coach"
}

func parseCoach(line string) (int, orchestrator.Mode, bool) {
	args := strings.Fields(line)
	mode := orchestrator.Multi
	if len(args) < 2 || len(args) > 3 {
		return 0, mode, false
	}
	if len(args) == 3 {
		mode = orchestrator.Mode(args[2])
	}
	n, err := strconv.Atoi(args[1])
	return n, mode, err == nil && n >= 10 && n <= 120 && mode.Valid()
}

func (b *bot) coachEngine(db *postgres.Store) *orchestrator.Engine {
	var plan orchestrator.Planner
	if model, ok := b.app.Session.Model.(chat.Bridge); ok {
		plan = orchestrator.ModelPlanner{Model: model}
	}
	return orchestrator.New(db, orchestrator.IndexFinder{Engine: reviewrag.Engine{Index: b.app.Index, Scorer: db}}, plan)
}

func (b *bot) coach(ctx context.Context, line string, now time.Time) (string, *reviewCitationGuard) {
	minutes, mode, ok := parseCoach(line)
	if !ok {
		return coachHelp, nil
	}
	if b.studyCoach == nil {
		return "学习教练需要 PostgreSQL 学习仓储。", nil
	}
	guard := &reviewCitationGuard{Project: b.Project}
	if b.qualityEnabled && !b.evaluationReady(ctx, b.Project, now) {
		return evaluationHeld, guard
	}
	scope := learning.Scope{Owner: b.app.Session.ID, Project: b.Project}
	res, err := b.studyCoach.Run(ctx, orchestrator.Request{Scope: scope, At: now, Minutes: minutes, Mode: mode})
	if err != nil {
		return "学习教练暂时无法完成本次查询，请稍后重试。", guard
	}
	guard.Sources = res.Revisions()
	guard.Evaluation = b.qualityEnabled
	return res.Display(), guard
}
