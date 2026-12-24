package wechat

import (
	"context"
	"time"

	"personal-agent/internal/learning"
	"personal-agent/internal/quiz"
)

func (b *bot) quizCommand(ctx context.Context, id, key, line, token string, now time.Time) error {
	if b.db == nil {
		b.markSeen(id, token)
		b.queue("学习测验需要 PostgreSQL 存储。", token)
		return b.save()
	}
	owner := b.app.Session.ID
	raw, err := b.db.ApplyWechatQuiz(ctx, owner, key, func(ctx context.Context, previous []byte, repo quiz.Repository) ([]byte, error) {
		draft := bot{app: b.app}
		if err := draft.restoreDatabaseState(previous); err != nil {
			return nil, err
		}
		draft.markSeen(id, token)
		// Quiz answers never enter Session.Reply or the memory extraction queue.
		service := quiz.Service{Repository: repo, Grader: quiz.VersionedGrader{}}
		reply, err := service.Execute(ctx, learning.Scope{Owner: owner, Project: draft.Project}, line, now)
		if err != nil {
			return nil, err
		}
		draft.queue(reply, token)
		return draft.state.databaseJSON()
	})
	if err != nil {
		return err
	}
	return b.restoreDatabaseState(raw)
}
