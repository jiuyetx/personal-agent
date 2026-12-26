package wechat

import (
	"context"
	"errors"
	"strings"
	"time"

	"personal-agent/internal/knowledge"
	"personal-agent/internal/learning"
	"personal-agent/internal/orchestrator"
	"personal-agent/internal/quiz"
	"personal-agent/internal/reviewrag"
)

type reviewCitationGuard struct {
	Episode    bool                     `json:",omitempty"`
	ToolTicket string                   `json:",omitempty"`
	ReadTool   string                   `json:",omitempty"`
	ObservedAt time.Time                `json:"-"`
	Recommend  bool                     `json:"-"`
	CoachEpoch *uint64                  `json:",omitempty"`
	Steps      []orchestrator.TraceStep `json:"-"`
	Project    string
	Evaluation bool `json:",omitempty"`
	Sources    []knowledge.Revision
}

func isQuizExplain(text string) bool {
	fields := strings.Fields(text)
	return len(fields) >= 2 && fields[0] == "/quiz" && fields[1] == "explain"
}

func (b *bot) explainQuiz(ctx context.Context, line string, at time.Time) (string, *reviewCitationGuard) {
	fields := strings.Fields(line)
	if len(fields) != 3 || !quiz.ValidID(fields[2]) {
		return "用法 /quiz explain 题号。", nil
	}
	if b.db == nil {
		return "错题复习需要 PostgreSQL 测验仓储。", nil
	}
	ctx, cancel := context.WithTimeout(ctx, 16*time.Second)
	defer cancel()
	scope := learning.Scope{Owner: b.app.Session.ID, Project: b.Project}
	r, err := b.db.QuizRecord(ctx, scope, fields[2])
	if errors.Is(err, quiz.ErrNotFound) {
		return "当前项目找不到该题。", nil
	}
	if err != nil {
		return "错题记录暂时无法查询，请稍后重试。", nil
	}
	if r.Attempt == nil {
		return "请先作答，再查看复习证据。", nil
	}
	if r.Decision() == quiz.Pass {
		return "当前判定已通过。可发 /quiz review " + r.ID + " 核对原评分依据。", nil
	}
	g, ok := reviewrag.ForQuiz(r.Spec.Key, r.Spec.Version)
	if !ok {
		return "该题版本尚无复习检索配置。", nil
	}
	engine := reviewrag.Engine{Index: b.app.Index, Scorer: b.db}
	result, err := engine.Run(ctx, scope.Project, at, g, reviewrag.Agentic)
	if err != nil {
		return "笔记暂时无法检索，请稍后重试。", nil
	}
	if len(result.Revisions) == 0 {
		return result.Display(), nil
	}
	reply := result.Display()
	if r.Decision() == quiz.Pending {
		reply = "答卷仍待复核，以下为复习参考。\n" + reply
	}
	return reply, &reviewCitationGuard{Project: scope.Project, Sources: result.Revisions}
}

const staleReview = "复习资料已变更或不再可用。请在原项目重新查询。"

func (b *bot) queueReview(reply, token string, guard *reviewCitationGuard, at time.Time) {
	d := delivery{Text: reply, Review: guard}
	b.checkReview(&d, at)
	b.queueGuarded(d.Text, token, d.Review)
}

func (b *bot) queueGuarded(reply, token string, guard *reviewCitationGuard) {
	start := len(b.Pending)
	b.queue(reply, token)
	for i := start; i < len(b.Pending); i++ {
		b.Pending[i].Review = guard
	}
}

func (b *bot) checkReview(d *delivery, at time.Time) {
	g := d.Review
	if g == nil {
		return
	}
	if b.app == nil || b.Project != g.Project || len(g.Sources) > 0 && !b.app.Index.Current(g.Project, g.Sources, at) {
		d.Text, d.Review = staleReview, nil
		return
	}
	if !b.toolDeliveryValid(g, at) {
		d.Text, d.Review = "操作已处理、过期或权限已变化，请查看 /tools pending。", nil
		return
	}
	if g.CoachEpoch != nil && !b.coachEpochValid(g.Project, *g.CoachEpoch) {
		d.Text, d.Review = coachDisabled, nil
		return
	}
	if g.Evaluation && !b.evaluationReady(context.Background(), g.Project, at) {
		d.Text, d.Review = evaluationHeld, nil
	}
}

// explainRoutes answers /quiz explain lookups; in cloud mode explain lines
// are enqueued as jobs earlier, so this only fires for local deployments.
func explainRoutes() []routeHandler {
	return []routeHandler{func(r *routeRequest) (bool, error) {
		if !isQuizExplain(r.line) {
			return false, nil
		}
		reply, guard := r.b.explainQuiz(r.ctx, r.line, r.now)
		r.b.queueReview(reply, r.in.Token, guard, r.now)
		return true, r.b.save()
	}}
}
