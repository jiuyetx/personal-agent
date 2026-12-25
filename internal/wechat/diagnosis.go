package wechat

import (
	"context"
	"strings"
	"time"

	"personal-agent/internal/diagnosis"
	"personal-agent/internal/learning"
	"personal-agent/internal/orchestrator"
	"personal-agent/internal/reviewrag"
)

func (b *bot) diagnose(ctx context.Context, scope learning.Scope, minutes int, at time.Time, guard *reviewCitationGuard, recap bool) (string, *coachProposal) {
	start := time.Now()
	a, s, err := b.qualityReader().snapshot(ctx, scope, at)
	progress := orchestrator.TraceStep{Name: "progress", Outcome: orchestrator.TraceOutcome(err)}
	if err != nil || a.Blocked {
		if err == nil {
			progress.Outcome = "blocked"
		}
		progress.Duration = time.Since(start)
		guard.Steps = append(guard.Steps, progress)
		return evaluationHeld, nil
	}
	var tasks []diagnosis.Task
	for _, p := range s.Plans {
		if p.Project != scope.Project || !trackable(&p) {
			continue
		}
		for i, step := range p.Steps {
			n := i + 1
			if !p.Completed[n].IsZero() || p.Moved[n] != "" {
				continue
			}
			tasks = append(tasks, diagnosis.Task{
				Ref: learning.StepRef{PlanID: p.ID, Step: n}, Due: p.Date, Text: step.Task, Minutes: step.Minutes,
			})
		}
	}
	report := diagnosis.Compare(a.Steps(), at)
	progress.Duration = time.Since(start)
	start = time.Now()
	attempts, err := b.db.RecentStudyAttempts(ctx, scope, at)
	grades := orchestrator.TraceStep{Name: "quiz", Duration: time.Since(start), Outcome: orchestrator.TraceOutcome(err)}
	start = time.Now()
	plan := diagnosis.Recommend(minutes, tasks, attempts, err == nil)
	if plan.Task != nil {
		progress.Evidence = []string{plan.Task.Ref.PlanID}
	}
	if plan.Attempt != nil {
		grades.Evidence = []string{plan.Attempt.ID}
	} else if err == nil {
		grades.Outcome = "empty"
	}
	schedule := orchestrator.TraceStep{Name: "schedule", Duration: time.Since(start), Outcome: "ok"}
	engine := reviewrag.Engine{Index: b.app.Index, Scorer: b.db}
	refs, notes := studyMaterials(ctx, engine, scope.Project, at, &plan, guard)
	start = time.Now()
	proposal := newCoachProposal(scope.Project, at, plan)
	for i := range proposal.Options {
		proposal.Options[i].CoachSources = guard.Sources
	}
	guard.Evaluation = true
	lines := []string{
		"学习诊断 · " + digestScope(scope.Project),
		report.Display(),
		"口径 · 按首次到期周统计已到期的确认任务，两周均按当前时点评价。贡献为统计分解。",
		plan.Display(),
	}
	if refs != "" {
		lines = append(lines, refs)
	}
	schedule.Duration += time.Since(start)
	guard.Steps = append(guard.Steps, progress, grades)
	guard.Steps = append(guard.Steps, notes...)
	guard.Steps = append(guard.Steps, schedule)
	text := strings.Join(lines, "\n")
	if recap {
		text = b.withStudyRecap(ctx, scope, at, text, guard, a, s)
	}
	if ctx.Err() != nil {
		guard.Steps = append(guard.Steps, orchestrator.TraceStep{Name: "coach", Outcome: orchestrator.TraceOutcome(ctx.Err())})
		return "学习教练本次查询已中止，请稍后重试。", nil
	}
	return text, &proposal
}

// Use the selected attempt's versioned skill, never the learner's answer or
// the text of a task, to look up approved material. Evidence augments the
// existing exercise without extending its budget.
func studyMaterials(ctx context.Context, engine reviewrag.Engine, project string, at time.Time, plan *diagnosis.Recommendation, guard *reviewCitationGuard) (string, []orchestrator.TraceStep) {
	trace := orchestrator.TraceStep{Name: "notes", Outcome: "skipped"}
	if plan.Attempt == nil {
		return "", []orchestrator.TraceStep{trace}
	}
	guide, ok := reviewrag.ForQuiz(plan.Attempt.Key, plan.Attempt.Version)
	if !ok {
		return "该题版本暂无复习笔记配置。", []orchestrator.TraceStep{trace}
	}
	start := time.Now()
	sub, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	result, err := engine.Run(sub, project, at, guide, reviewrag.Agentic)
	trace.Duration = time.Since(start)
	trace.Outcome = orchestrator.TraceOutcome(err)
	if err != nil {
		return "笔记检索暂不可用，已保留本次练习。", orchestrator.NoteTrace(trace, result)
	}
	if len(result.Revisions) == 0 || len(result.Sources) != len(result.Revisions) {
		trace.Outcome = "empty"
		return "当前项目暂无足够的复习证据，已保留本次练习。", orchestrator.NoteTrace(trace, result)
	}

	var labels []string
	for _, source := range result.Sources {
		if source.Principle != "" && !plan.HasPrinciple {
			plan.HasPrinciple = true
			labels = append(labels, "原理 ["+source.Hit.ID+"]")
		}
		if source.Counterexample != "" && !plan.HasCounterexample {
			plan.HasCounterexample = true
			labels = append(labels, "反例 ["+source.Hit.ID+"]")
		}
	}
	if !plan.HasCounterexample {
		labels = append(labels, "反例证据不足")
	}
	if !plan.HasPrinciple {
		labels = append(labels, "原理证据不足")
	}
	guard.Sources = result.Revisions
	return "复习笔记 · " + strings.Join(labels, " · ") + "。发 /read 笔记编号 查看。", orchestrator.NoteTrace(trace, result)
}
