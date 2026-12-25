package wechat

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"personal-agent/internal/learning"
	"personal-agent/internal/planner"
	"personal-agent/internal/quiz"
)

type retestCycle struct {
	Project, Baseline, Ticket string
	Before                    quiz.Decision
	Practiced                 time.Time
}

func (r retestCycle) window() (opens, target, closes time.Time) {
	d := r.Practiced.In(china)
	day := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, china)
	return day.AddDate(0, 0, 6), day.AddDate(0, 0, 7), day.AddDate(0, 0, 9)
}

func (b *bot) practiceDone(p *planner.Run, step int, now time.Time) string {
	ref, ok := p.Practice[step]
	if !ok {
		return ""
	}
	if _, exists := b.Retests[ref.Plan]; exists {
		return ""
	}
	if ref.Baseline == "" || ref.Decision == "" {
		return "\n尚无已判定的诊断答卷，暂未登记复测。发 /quiz diagnose " + ref.Plan + " [考点] 领题或查看进度。"
	}
	if b.Retests == nil {
		b.Retests = make(map[string]retestCycle)
	}
	cycle := retestCycle{Project: p.Project, Baseline: ref.Baseline, Before: quiz.Decision(ref.Decision), Practiced: now}
	b.Retests[ref.Plan] = cycle
	_, target, _ := cycle.window()
	return fmt.Sprintf("\n已登记复测 · 建议 %s · /retest %s", target.Format(time.DateOnly), ref.Plan)
}

func (b *bot) practiceUndone(p *planner.Run, step int) {
	if ref, ok := p.Practice[step]; ok && b.Retests[ref.Plan].Ticket == "" {
		delete(b.Retests, ref.Plan)
	}
}

func (b *bot) retest(ctx context.Context, scope learning.Scope, service quiz.Service, line string, at time.Time) (string, error) {
	args := strings.Fields(line)
	if len(args) == 1 {
		return b.retestReport(ctx, scope, service.Repository, at)
	}
	if len(args) != 2 || !quiz.ValidID(args[1]) {
		return "用法 /retest 或 /retest 计划编号。", nil
	}
	id := args[1]
	c, ok := b.Retests[id]
	if !ok || c.Project != scope.Project {
		return "当前项目没有该复测。请先完成教练计划里的测验练习。", nil
	}
	opens, target, closes := c.window()
	if at.Before(opens) {
		return fmt.Sprintf("复测 %s 开放，建议 %s 作答。", opens.Format(time.DateOnly), target.Format(time.DateOnly)), nil
	}
	if c.Ticket != "" {
		saved, err := service.Repository.Get(ctx, scope, c.Ticket)
		if err != nil {
			return "", err
		}
		if saved.Attempt != nil {
			return saved.Feedback(false), nil
		}
		if at.Before(saved.ExpiresAt) {
			return saved.Ticket.Display(), nil
		}
	}
	if !at.Before(closes) {
		return "复测窗口已结束。该项未测，查看 /retest。", nil
	}
	baseline, err := service.Repository.Get(ctx, scope, c.Baseline)
	if err != nil {
		return "", err
	}
	if baseline.Attempt == nil || baseline.Decision() == quiz.Pending {
		return "请先完成原答卷复核。", nil
	}
	next, ok := quiz.Followup(baseline.Spec)
	if !ok {
		return "该版本暂无同考点复测题。", nil
	}
	expires := at.Add(24 * time.Hour)
	if expires.After(closes) {
		expires = closes
	}
	next.OriginalID = c.Baseline
	ticket, err := service.Issue(ctx, scope, next, at, expires)
	if err != nil {
		return "", err
	}
	c.Ticket = ticket.ID
	b.Retests[id] = c
	return "同考点换题复测\n" + ticket.Display(), nil
}

// Reports can read decisions but have no reason to issue or grade a quiz.
type decisionReader interface {
	Decisions(context.Context, learning.Scope, []string, time.Time) (map[string]quiz.Judgment, error)
}

// Only closed windows contribute to the rates. A valid retest still counts
// towards coverage if its original grade cannot be verified for comparison.
type retestSummary struct {
	Eligible, Covered, Passed, Missing, Pending int
	Paired, Improved, Regressed                 int
	Unclosed, OpenPending                       int
	open                                        []string
	repeated                                    []retestMistake
}

type retestMistake struct {
	name, original, ticket string
	submitted              time.Time
}

func (b *bot) retestSummary(ctx context.Context, scope learning.Scope, repo decisionReader, at time.Time) (retestSummary, error) {
	// Read both grades at the same point in time. The recorded Before value
	// can be stale after a manual correction of the original answer.
	var ids []string
	for _, c := range b.Retests {
		if c.Project != scope.Project || at.Before(c.Practiced) || c.Ticket == "" {
			continue
		}
		ids = append(ids, c.Ticket)
		if c.Baseline != "" {
			ids = append(ids, c.Baseline)
		}
	}
	decisions, err := repo.Decisions(ctx, scope, ids, at)
	if err != nil {
		return retestSummary{}, err
	}
	var s retestSummary
	for id, c := range b.Retests {
		if c.Project != scope.Project || at.Before(c.Practiced) {
			continue
		}
		from, target, until := c.window()
		original, known := decisions[c.Baseline]
		retest, answered := decisions[c.Ticket]
		name, sameSkill := quiz.PairedSkill(original, retest)
		d := retest.Decision
		// A ticket may predate OriginalID. Accept a historical link from
		// the cycle only when the known pair and timestamps agree.
		if answered && (retest.SubmittedAt.Before(from) || !retest.SubmittedAt.Before(until) ||
			retest.OriginalID != "" && retest.OriginalID != c.Baseline ||
			known && (!sameSkill || original.SubmittedAt.After(c.Practiced))) {
			d = ""
		}
		if at.Before(until) {
			s.Unclosed++
			switch d {
			case "":
				when := target.Format(time.DateOnly)
				if !at.Before(from) {
					when += " · 可作答"
				}
				s.open = append(s.open, fmt.Sprintf("%s · /retest %s", when, id))
			case quiz.Pending:
				s.OpenPending++
			}
			continue
		}
		s.Eligible++
		switch d {
		case quiz.Pending:
			s.Pending++
		case quiz.Pass, quiz.Fail:
			s.Covered++
			if d == quiz.Pass {
				s.Passed++
			}
			before := original.Decision
			if before != quiz.Pass && before != quiz.Fail {
				continue
			}
			s.Paired++
			if before == quiz.Fail && d == quiz.Pass {
				s.Improved++
			}
			if before == quiz.Pass && d == quiz.Fail {
				s.Regressed++
			}
			if before == quiz.Fail && d == quiz.Fail {
				s.repeated = append(s.repeated, retestMistake{name, c.Baseline, c.Ticket, retest.SubmittedAt})
			}
		default:
			s.Missing++
		}
	}
	slices.Sort(s.open)
	slices.SortFunc(s.repeated, func(x, y retestMistake) int {
		return cmp.Or(y.submitted.Compare(x.submitted), strings.Compare(x.ticket, y.ticket))
	})
	return s, nil
}

func (b *bot) retestReport(ctx context.Context, scope learning.Scope, repo decisionReader, at time.Time) (string, error) {
	s, err := b.retestSummary(ctx, scope, repo, at)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	fmt.Fprintf(&out, "七天复测 · %s\n完整窗口应测 %d 项，已有效复测 %d 项，缺测 %d 项，待复核 %d 项。\n",
		digestScope(scope.Project), s.Eligible, s.Covered, s.Missing, s.Pending)
	fmt.Fprintf(&out, "覆盖率 %s · 通过率 %s。\n", ratio(s.Covered, s.Eligible), ratio(s.Passed, s.Covered))
	if s.Unclosed != 0 {
		fmt.Fprintf(&out, "另有 %d 项复测窗口尚未结束，暂不计入。\n", s.Unclosed)
	}
	if s.OpenPending != 0 {
		fmt.Fprintf(&out, "仍在窗口内待复核 %d 项。\n", s.OpenPending)
	}
	if s.Paired != 0 {
		fmt.Fprintf(&out, "配对变化 · 未通过→通过 %d 项，通过→未通过 %d 项。\n", s.Improved, s.Regressed)
	}
	if n := s.Covered - s.Paired; n > 0 {
		fmt.Fprintf(&out, "有 %d 项无法核实原答卷判定，未计入配对变化。\n", n)
	}
	if s.Paired > 0 {
		fmt.Fprintf(&out, "隔周仍未通过 %d 项。\n", len(s.repeated))
	}
	for _, item := range s.repeated[:min(5, len(s.repeated))] {
		fmt.Fprintf(&out, "%s · %s · 原题 %s · 复测 %s\n", item.submitted.In(china).Format(time.DateOnly), item.name, item.original, item.ticket)
	}
	if len(s.repeated) > 0 {
		fmt.Fprintln(&out, "以上最多显示最近 5 项，发 /quiz review 题号 核对。")
	}
	for _, item := range s.open[:min(5, len(s.open))] {
		fmt.Fprintln(&out, item)
	}
	return strings.TrimSpace(out.String()), nil
}

func ratio(n, d int) string {
	if d == 0 {
		return "暂无数据"
	}
	return fmt.Sprintf("%d/%d（%.1f%%）", n, d, 100*float64(n)/float64(d))
}

func (b *bot) retestReminder(at time.Time) string {
	var next string
	for id, c := range b.Retests {
		_, target, closes := c.window()
		if c.Project == b.Project && c.Ticket == "" && !at.Before(target) && at.Before(closes) && (next == "" || id < next) {
			next = id
		}
	}
	if next != "" {
		return "有同考点复测可领 · /retest " + next
	}
	return ""
}
