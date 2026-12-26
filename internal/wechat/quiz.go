package wechat

import (
	"context"
	"strings"
	"time"

	"personal-agent/internal/learning"
	"personal-agent/internal/quiz"
)

func (b *bot) quizCommand(ctx context.Context, id, key, line, token string, now time.Time) error {
	fields := strings.Fields(line)
	if b.db == nil {
		b.markSeen(id, token)
		if fields[0] == "/coach" {
			b.queue("学习复盘需要 PostgreSQL 存储。", token)
		} else {
			b.queue("学习测验需要 PostgreSQL 存储。", token)
		}
		return b.save()
	}
	// Check data freshness before taking the session lock. The outbox checks
	// it again at delivery, including on a retry after a restart.
	ready := fields[0] != "/coach" || !b.qualityEnabled || b.evaluationReady(ctx, b.Project, now)
	owner := b.app.Session.ID
	raw, err := b.db.ApplyWechatQuiz(ctx, owner, key, func(ctx context.Context, previous []byte, repo quiz.Repository) ([]byte, error) {
		draft := bot{app: b.app}
		if err := draft.restoreDatabaseState(previous); err != nil {
			return nil, err
		}
		draft.markSeen(id, token)
		if draft.Project != b.Project {
			draft.queue(staleReview, token)
			return draft.state.databaseJSON()
		}
		// Quiz answers never enter Session.Reply or the memory extraction queue.
		service := quiz.Service{Repository: repo, Grader: quiz.VersionedGrader{}}
		scope := learning.Scope{Owner: owner, Project: draft.Project}
		var reply string
		var err error
		guard := &reviewCitationGuard{Project: scope.Project}
		switch fields[0] {
		case "/coach":
			if !ready {
				reply = evaluationHeld
			} else {
				reply, err = draft.coachReview(ctx, scope, repo, fields[2:], now)
				guard = &reviewCitationGuard{Project: scope.Project, Evaluation: b.qualityEnabled}
			}
		case "/retest":
			reply, err = draft.retest(ctx, scope, service, line, now)
		default:
			if fields[0] == "/quiz" && len(fields) >= 2 && fields[1] == "diagnose" {
				reply, err = draft.diagnosticQuiz(ctx, scope, service, fields[2:], now)
			} else {
				var status string
				service.OnGrade = func(id string, d quiz.Decision, submitted time.Time) {
					status = draft.diagnosticGrade(id, d, submitted)
				}
				reply, err = service.Execute(ctx, scope, line, now)
				reply += status
			}
		}
		if err != nil {
			return nil, err
		}
		draft.queueGuarded(reply, token, guard)
		return draft.state.databaseJSON()
	})
	if err != nil {
		return err
	}
	return b.restoreDatabaseState(raw)
}

// quizRoutes registers the quiz command family. /quiz explain is carved out
// here so it falls through to the post-seen explain handler.
func quizRoutes() []routeHandler {
	return []routeHandler{func(r *routeRequest) (bool, error) {
		switch r.cmd {
		case "/quiz", "/answer", "/retest":
		default:
			return false, nil
		}
		if isQuizExplain(r.line) {
			return false, nil
		}
		return true, r.b.quizCommand(r.ctx, r.id, r.key, r.line, r.in.Token, r.now)
	}}
}
