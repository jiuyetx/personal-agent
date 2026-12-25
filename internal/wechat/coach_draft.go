package wechat

import (
	"context"
	"fmt"
	"strings"
	"time"

	"personal-agent/internal/diagnosis"
	"personal-agent/internal/planner"
	"personal-agent/internal/quiz"
)

type coachProposal struct {
	Options [2]planner.Run
	ShownAt time.Time `json:",omitzero"`
}

func newCoachProposal(project string, at time.Time, r diagnosis.Recommendation) coachProposal {
	base := planner.NewRun(project, at)
	base.Date = at.In(china).Format(time.DateOnly)
	base.Status = planner.Draft
	base.Coach = true
	base.Trace = []string{"根据学习诊断生成"}
	var proposal coachProposal
	for i, option := range r.Options {
		run := base
		run.Title = option.Title
		for _, block := range option.Blocks {
			run.Steps = append(run.Steps, planner.Step{Task: r.Describe(block), Minutes: block.Minutes})
			if r.Attempt == nil && block.Action == diagnosis.SelfTest {
				// Reserve the step, but issue nothing until the owner approves
				// this plan and explicitly requests a diagnostic question.
				run.Practice = map[int]planner.Practice{len(run.Steps): {Plan: run.ID}}
				run.Steps[len(run.Steps)-1].Task += " · 确认后发 /quiz diagnose " + run.ID + " [考点]"
			}
			if r.Attempt != nil && (block.Action == diagnosis.RetryQuiz ||
				block.Action == diagnosis.SelfTest && r.Attempt.Decision == quiz.Pass) {
				run.Practice = map[int]planner.Practice{len(run.Steps): {
					Plan: run.ID, Baseline: r.Attempt.ID, Decision: string(r.Attempt.Decision),
				}}
			}
		}
		proposal.Options[i] = run
	}
	return proposal
}

// Proposals live in the same state snapshot as their reply. A stale worker
// result cannot install a proposal into a different project.
func (b *bot) queueCoach(text, token string, guard *reviewCitationGuard, p *coachProposal, at time.Time) {
	reply := delivery{Text: text, Review: guard}
	started := time.Now()
	b.checkReview(&reply, at)
	reply.Text = b.withCoachFallback(reply.Text, reply.Review, at)
	b.recordCoachTrace(guard, p, at, reply, time.Since(started))
	if p != nil && reply.Review != nil {
		if b.CoachProposals == nil {
			b.CoachProposals = make(map[string]coachProposal)
		}
		for project, old := range b.CoachProposals {
			if at.Sub(old.Options[0].Created) >= 24*time.Hour {
				delete(b.CoachProposals, project)
			}
		}
		b.CoachProposals[b.Project] = *p
		id := p.Options[0].ID
		reply.Text += fmt.Sprintf("\n草稿 %s · 选 A 或 B\n/coach choose %s a\n/coach choose %s b\n跳过 /coach skip %s 时间|主题|其他", id, id, id, id)
	}
	start := len(b.Pending)
	b.queueGuarded(reply.Text, token, reply.Review)
	if p != nil && reply.Review != nil {
		for i := start; i < len(b.Pending); i++ {
			b.Pending[i].CoachID = p.Options[0].ID
			b.Pending[i].CoachLast = i == len(b.Pending)-1
		}
	}
}

func isCoachChoice(line string) bool {
	a := strings.Fields(line)
	return len(a) >= 2 && a[0] == "/coach" && a[1] == "choose"
}

func (b *bot) coachChangesAllowed(ctx context.Context, line string, at time.Time) bool {
	a := strings.Fields(line)
	if isCoachChoice(line) {
		p, exists := b.CoachProposals[b.Project]
		if exists && len(a) >= 4 && a[2] == p.Options[0].ID && at.Sub(p.Options[0].Created) < 24*time.Hour {
			return b.evaluationReady(ctx, b.Project, at)
		}
	}
	if len(a) == 3 && a[0] == "/approve" {
		if p := b.planByID(a[1]); p != nil && p.Coach && p.Status == planner.Draft {
			return b.evaluationReady(ctx, b.Project, at)
		}
	}
	return true
}

// A draft can outlive its evidence. Revalidate on every selection and
// before the first approval, including after restoring a saved session.
func (b *bot) coachSourcesCurrent(p *planner.Run, at time.Time) bool {
	return p.Project == b.Project && (len(p.CoachSources) == 0 ||
		(b.app != nil && b.app.Index.Current(p.Project, p.CoachSources, at)))
}

func (b *bot) chooseCoach(line string, at time.Time) string {
	a := strings.Fields(line)
	if len(a) < 4 || len(a) > 5 || !quiz.ValidID(a[2]) || (a[3] != "a" && a[3] != "b") {
		return "用法 /coach choose 草稿编号 a|b [HH:MM]，时间用北京时间。"
	}
	if existing := b.planByID(a[2]); existing != nil {
		if !b.coachSourcesCurrent(existing, at) {
			return staleReview
		}
		return preview(*existing, at)
	}
	proposal, ok := b.CoachProposals[b.Project]
	if !ok || a[2] != proposal.Options[0].ID || at.Sub(proposal.Options[0].Created) >= 24*time.Hour {
		return "当前项目的教练草稿已失效，请重新发送 /coach 45。"
	}
	if b.planCapacityReached(at) {
		return "请先处理已有草稿和待归档计划。"
	}
	run := proposal.Options[a[3][0]-'a']
	if !b.coachSourcesCurrent(&run, at) {
		return staleReview
	}
	run.CoachShownAt = proposal.ShownAt
	run.Date = at.In(china).Format(time.DateOnly)
	if len(a) == 5 {
		clock, ok := digestTime(a[4])
		if !ok {
			return "请输入北京时间 HH:MM。"
		}
		run.Reminder, _ = time.ParseInLocation(time.DateOnly+" 15:04", run.Date+" "+clock, china)
		if !run.Reminder.After(at) {
			return "提醒时间需要晚于当前时间。"
		}
	}
	if !run.Document.Valid() {
		return "草稿校验失败，请重新发送 /coach 45。"
	}
	run.ApprovalVersion = approvalVersion(run)
	b.record(run, at)
	if !run.CoachShownAt.IsZero() {
		b.usage().Selected++
	}
	delete(b.CoachProposals, b.Project)
	return preview(run, at)
}
