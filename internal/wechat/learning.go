package wechat

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"personal-agent/internal/analytics"
	"personal-agent/internal/learning"
	"personal-agent/internal/planner"
	"personal-agent/internal/postgres"
	"personal-agent/internal/tools"
)

func (b *bot) startLearning(ctx context.Context, db *postgres.Store) error {
	seed, err := b.state.databaseJSON()
	if err != nil {
		return err
	}
	raw, err := db.InitWechatLearning(ctx, b.app.Session.ID, seed, learningSnapshots)
	if err != nil {
		return err
	}
	if err = b.restoreDatabaseState(raw); err != nil {
		return err
	}
	b.db = db
	b.studyCoach = b.coachEngine(db)
	if b.qualityEnabled {
		reader := b.qualityReader()
		b.learningTools = tools.NewLearning(b.app.Session.ID, db, reader, b.app.Index, db, reader)
	} else {
		b.learningTools = tools.NewLearning(b.app.Session.ID, db, db, b.app.Index, db, db)
	}
	return nil
}

func (s state) databaseJSON() ([]byte, error) {
	s.Account = account{}
	return json.Marshal(s)
}

func (b *bot) restoreDatabaseState(raw []byte) error {
	var s state
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	s.Account = b.Account
	if s.LearningQuery != nil && (b.app == nil || s.LearningQuery.Scope != (learning.Scope{Owner: b.app.Session.ID, Project: s.Project})) {
		s.LearningQuery = nil
	}
	b.state = s
	return nil
}

// Only current endpoints are imported. Walk retained ancestors when possible
// to find the original due date, without inventing transitions or timestamps.
func learningSnapshots(raw []byte, captured time.Time) ([]learning.Event, error) {
	var s state
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, err
	}
	plans := make(map[string]*planner.Run)
	for i := range s.Plans {
		p := &s.Plans[i]
		if trackable(p) {
			plans[p.ID] = p
		}
	}
	var events []learning.Event
	for i := range s.Plans {
		p := &s.Plans[i]
		if plans[p.ID] != p {
			continue
		}
		for i := range p.Steps {
			step := i + 1
			if p.Moved[step] != "" {
				continue
			}
			current := learning.StepRef{PlanID: p.ID, Step: step}
			root, date := snapshotRoot(plans, p, step)
			events = append(events, learning.Event{
				Scope: learning.Scope{Project: p.Project}, Kind: learning.Imported,
				Root: root, Step: current, DueDate: p.Date,
				PlannedMinutes: p.Steps[i].Minutes, ActualMinutes: p.ActualMinutes[step],
				OccurredAt: captured, RecordedAt: captured,
				Snapshot: &learning.Snapshot{OriginalDueDate: date, CompletedAt: p.Completed[step]},
			})
		}
	}
	return events, nil
}

func snapshotRoot(plans map[string]*planner.Run, p *planner.Run, step int) (learning.StepRef, string) {
	current := learning.StepRef{PlanID: p.ID, Step: step}
	for len(p.Carry) > 0 {
		if step > len(p.Carry) {
			return current, ""
		}
		ref := p.Carry[step-1]
		prev := plans[ref.Plan]
		if prev == nil || prev.Project != p.Project || ref.Step < 1 || ref.Step > len(prev.Steps) ||
			prev.Moved[ref.Step] != p.ID || prev.Date >= p.Date {
			return current, ""
		}
		p, step = prev, ref.Step
	}
	return learning.StepRef{PlanID: p.ID, Step: step}, p.Date
}

func (b *bot) recordLearning(e learning.Event, at time.Time) {
	if b.events == nil {
		return
	}
	e.Project, e.Root = b.Project, e.Step
	e.OccurredAt, e.RecordedAt = at, at
	*b.events = append(*b.events, e)
}

func (b *bot) applyLearning(ctx context.Context, id, key, line, token string, now, sourceAt time.Time) error {
	allowed := b.coachChangesAllowed(ctx, line, now)
	raw, err := b.db.ApplyWechatLearning(ctx, b.app.Session.ID, key, now, func(previous []byte) ([]byte, []learning.Event, error) {
		draft := bot{app: b.app, state: state{Account: b.Account}, inboundTrace: ctx}
		if err := draft.restoreDatabaseState(previous); err != nil {
			return nil, nil, err
		}
		for _, seen := range draft.Seen {
			if seen == id {
				return previous, nil, nil
			}
		}
		draft.markSeen(id, token)
		var denial string
		switch {
		case b.Project != draft.Project:
			denial = staleReview
		case isCoachChoice(line) && draft.CoachSettings[draft.Project].Disabled:
			denial = coachDisabled
		case !allowed:
			denial = evaluationHeld
		}
		if denial != "" {
			draft.queue(denial, token)
			next, err := draft.state.databaseJSON()
			return next, nil, err
		}
		var events []learning.Event
		draft.events = &events
		reply, handled := draft.workflowCommand(line, now)
		if !handled {
			return nil, nil, errors.New("未识别的学习命令")
		}
		for i := range events {
			events[i].SourceAt = sourceAt
		}
		draft.queueGuarded(reply, token, &reviewCitationGuard{Project: draft.Project})
		next, err := draft.state.databaseJSON()
		return next, events, err
	})
	if err != nil {
		return err
	}
	return b.restoreDatabaseState(raw)
}

func (b *bot) learn(ctx context.Context, id, key, line, token string, now time.Time) error {
	parts := strings.Fields(line)
	call := tools.Call{Access: tools.Read, Arguments: []byte("{}")}
	if len(parts) > 1 {
		value := strings.Join(parts[2:], " ")
		var field string
		switch parts[1] {
		case "week":
			call.Tool, field = tools.Progress, "date"
		case "notes":
			call.Tool, field = tools.Notes, "query"
		case "quiz":
			call.Tool, field = tools.Quizzes, "topic"
		case "ask":
			call.Tool, field = tools.Metrics, "question"
		}
		if field != "" && value != "" {
			call.Arguments, _ = json.Marshal(map[string]string{field: value})
		}
	}
	if b.learningTools == nil {
		b.markSeen(id, token)
		b.queue("学习工具需要 PostgreSQL 存储。", token)
		return b.save()
	}
	scope := learning.Scope{Owner: b.app.Session.ID, Project: b.Project}
	result, err := b.learningTools.InvokeWithLearningContext(ctx, scope, key, call, now, b.LearningQuery)
	if result.Duplicate {
		return nil
	}
	if err != nil {
		result.Text = "学习工具审计暂不可用，请稍后重试。"
	} else if result.Outcome == tools.OK && result.Query != nil {
		b.LearningQuery = &analytics.Conversation{Scope: scope, Query: *result.Query}
	}
	b.markSeen(id, token)
	b.queueReview(result.Text, token, &reviewCitationGuard{Project: scope.Project, Sources: result.Sources}, now)
	return b.save()
}

// learningRoutes registers the learning decision commands. They only route
// when a PostgreSQL repository is attached; otherwise the line falls through
// to the generic handler.
func learningRoutes() []routeHandler {
	return []routeHandler{func(r *routeRequest) (bool, error) {
		switch r.cmd {
		case "/approve", "/done", "/undo", "/carry":
		default:
			return false, nil
		}
		if r.b.db == nil {
			return false, nil
		}
		return true, r.b.applyLearning(r.ctx, r.id, r.key, r.line, r.in.Token, r.now, messageSourceTime(r.in.CreatedMS, r.now))
	}}
}

// learnRoutes registers /learn lookups on the rewritten line.
func learnRoutes() []routeHandler {
	return []routeHandler{func(r *routeRequest) (bool, error) {
		if r.cmd != "/learn" {
			return false, nil
		}
		return true, r.b.learn(r.ctx, r.id, r.key, r.line, r.in.Token, r.now)
	}}
}
