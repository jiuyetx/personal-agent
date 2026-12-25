package wechat

import (
	"context"
	"fmt"
	"time"

	"personal-agent/internal/learning"
	"personal-agent/internal/planner"
	"personal-agent/internal/quiz"
)

// A carry copies Practice.Plan from the original plan. Resolve the current
// step each time so an old copy cannot issue a second diagnosis.
func (b *bot) diagnosticStep(plan string) (*planner.Run, int) {
	for i := range b.Plans {
		p := &b.Plans[i]
		if p.Project != b.Project || !trackable(p) {
			continue
		}
		for step, ref := range p.Practice {
			if ref.Plan == plan && p.Moved[step] == "" && step > 0 && step <= len(p.Steps) {
				return p, step
			}
		}
	}
	return nil, 0
}

func (b *bot) diagnosticQuiz(ctx context.Context, scope learning.Scope, s quiz.Service, args []string, at time.Time) (string, error) {
	const usage = "用法 /quiz diagnose 计划编号 [go|java|postgres|rag]。"
	if len(args) < 1 || len(args) > 2 || !quiz.ValidID(args[0]) {
		return usage, nil
	}
	p, step := b.diagnosticStep(args[0])
	if p == nil || p.Project != scope.Project {
		return "当前项目没有该计划的已确认诊断步骤。", nil
	}
	ref := p.Practice[step]
	if ref.Baseline != "" {
		saved, err := s.Repository.Get(ctx, scope, ref.Baseline)
		if err != nil {
			return "", err
		}
		if saved.Attempt != nil {
			return "已关联答卷，不能重选诊断题。\n" + saved.Feedback(false), nil
		}
		if at.Before(saved.ExpiresAt) {
			return saved.Ticket.Display(), nil
		}
	}
	topic, _ := quiz.NormalizeTopic(scope.Project)
	if len(args) == 2 {
		topic, _ = quiz.NormalizeTopic(args[1])
	}
	if topic == "" {
		return "请明确诊断考点。" + usage, nil
	}
	issued, err := s.Repository.Issued(ctx, scope, topic)
	if err != nil {
		return "", err
	}
	q, ok := quiz.Pick(topic, issued)
	if !ok {
		return usage, nil
	}
	ticket, err := s.Issue(ctx, scope, q, at, at.Add(24*time.Hour))
	if err != nil {
		return "", err
	}
	ref.Baseline = ticket.ID
	p.Practice[step] = ref
	return "计划诊断题 · 作答判定并完成该步骤后登记七天复测。\n" + ticket.Display(), nil
}

// Either the /done or the valid answer can arrive first. The later one
// starts the window. A manual decision uses the original submission date.
func (b *bot) diagnosticGrade(id string, d quiz.Decision, submitted time.Time) string {
	for i := range b.Plans {
		p := &b.Plans[i]
		if p.Project != b.Project || len(p.Practice) == 0 || !trackable(p) {
			continue
		}
		for step, ref := range p.Practice {
			if ref.Baseline != id || ref.Decision != "" || p.Moved[step] != "" {
				continue
			}
			if d != quiz.Pass && d != quiz.Fail {
				return "\n诊断答卷待复核，暂未登记复测。"
			}
			ref.Decision = string(d)
			p.Practice[step] = ref
			done := p.Completed[step]
			if done.IsZero() {
				return fmt.Sprintf("\n已关联诊断答卷。完成练习后发 /done %s %d 登记复测。", p.ID, step)
			}
			if done.Before(submitted) {
				done = submitted
			}
			return b.practiceDone(p, step, done)
		}
	}
	return ""
}
