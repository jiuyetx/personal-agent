package wechat

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"personal-agent/internal/learning"
	"personal-agent/internal/planner"
)

type stepStatus struct {
	CompletedAt time.Time `json:",omitzero"`
	MovedTo     string    `json:",omitempty"`
}

func (b *bot) progressCommand(line string, now time.Time) (string, bool) {
	args := strings.Fields(line)
	if len(args) == 0 {
		return "", false
	}
	switch args[0] {
	case "/progress":
		if len(args) == 1 {
			return b.progressReport(now), true
		}
		plan := b.planByID(args[1])
		if len(args) == 2 && plan != nil && trackable(plan) {
			return b.progressDetails(plan), true
		}
		return "用法 /progress 或 /progress 计划编号", true
	case "/done", "/undo":
		if len(args) != 3 {
			return "用法 " + args[0] + " 计划编号 步骤编号", true
		}
		plan := b.planByID(args[1])
		step, err := strconv.Atoi(args[2])
		if err != nil || plan == nil || !trackable(plan) || step < 1 || step > len(plan.Steps) {
			return "请用 /progress 核对已确认计划的步骤编号。", true
		}
		if plan.Moved[step] != "" {
			return "该步骤已顺延，请用 /progress " + plan.Moved[step] + " 更新新计划。", true
		}
		ref := learning.StepRef{PlanID: plan.ID, Step: step}
		if args[0] == "/done" {
			if plan.Completed == nil {
				plan.Completed = make(map[int]time.Time)
			}
			if plan.Completed[step].IsZero() {
				plan.Completed[step] = now
				b.recordLearning(learning.Completed, ref, now, "", nil, "")
			}
		} else if !plan.Completed[step].IsZero() {
			delete(plan.Completed, step)
			b.recordLearning(learning.Undone, ref, now, "", nil, "")
		}
		return b.progressDetails(plan), true
	case "/carry":
		if len(args) != 1 {
			return "发送 /carry 查看当前项目的顺延草稿。", true
		}
		return b.carry(now), true
	case "/recommend":
		return b.recommend(now), true
	}
	return "", false
}

func (b *bot) planByID(id string) *planner.Run {
	for i := range b.Plans {
		if b.Plans[i].ID == id && b.Plans[i].Project == b.Project {
			return &b.Plans[i]
		}
	}
	return nil
}

func trackable(p *planner.Run) bool { return p.Status == planner.Approved && p.Document.Valid() }

func hasOpenSteps(p *planner.Run) bool {
	if !trackable(p) {
		return false
	}
	for i := range p.Steps {
		if info := progressState(p, i+1); info.CompletedAt.IsZero() && info.MovedTo == "" {
			return true
		}
	}
	return false
}

func progressState(plan *planner.Run, step int) stepStatus {
	return stepStatus{CompletedAt: plan.Completed[step], MovedTo: plan.Moved[step]}
}

func (b *bot) progressDetails(plan *planner.Run) string {
	var out strings.Builder
	fmt.Fprintf(&out, "%s · %s · %s\n", plan.Date, plan.Title, plan.ID)
	for i, step := range plan.Steps {
		status := "待完成"
		info := progressState(plan, i+1)
		if !info.CompletedAt.IsZero() {
			status = "已完成"
		}
		if info.MovedTo != "" {
			status = "已顺延至 " + info.MovedTo
		}
		fmt.Fprintf(&out, "%d. %s · %s（%d 分钟）\n", i+1, status, step.Task, step.Minutes)
	}
	fmt.Fprintf(&out, "标记完成 /done %s 步骤编号", plan.ID)
	return out.String()
}

type taskEntry struct {
	Ref      planner.StepRef
	Step     planner.Step
	Date     string
	Finished time.Time
}

func (b *bot) learning(now time.Time) (open, done []taskEntry) {
	day := now.In(china).Format(time.DateOnly)
	since := now.In(china).AddDate(0, 0, -6).Format(time.DateOnly)
	for _, plan := range b.Plans {
		if plan.Project != b.Project || !trackable(&plan) {
			continue
		}
		for i, step := range plan.Steps {
			info := progressState(&plan, i+1)
			item := taskEntry{Ref: planner.StepRef{Plan: plan.ID, Step: i + 1}, Step: step, Date: plan.Date, Finished: info.CompletedAt}
			switch {
			case info.MovedTo != "":
			case !info.CompletedAt.IsZero():
				if completed := info.CompletedAt.In(china).Format(time.DateOnly); completed >= since && completed <= day {
					done = append(done, item)
				}
			case plan.Date <= day:
				open = append(open, item)
			}
		}
	}
	slices.SortStableFunc(open, func(a, b taskEntry) int { return strings.Compare(a.Date, b.Date) })
	slices.SortStableFunc(done, func(a, b taskEntry) int { return b.Finished.Compare(a.Finished) })
	return open, done
}

func (b *bot) progressReport(now time.Time) string {
	open, done := b.learning(now)
	var out strings.Builder
	fmt.Fprintf(&out, "当前项目 · 截至今天待完成 %d 项 · 近 7 天完成 %d 项\n", len(open), len(done))
	for _, item := range open[:min(5, len(open))] {
		fmt.Fprintf(&out, "- %s · %s 第 %d 项 · %s\n", item.Date, item.Ref.Plan, item.Ref.Step, item.Step.Task)
	}
	fmt.Fprint(&out, "查看已确认计划 /plans")
	return out.String()
}

func (b *bot) recommend(now time.Time) string {
	open, done := b.learning(now)
	if len(open) > 0 {
		item := open[0]
		return fmt.Sprintf("先完成排期最早的待办（%s）\n%s（%d 分钟）\n完成后 /done %s %d", item.Date, item.Step.Task, item.Step.Minutes, item.Ref.Plan, item.Ref.Step)
	}
	if len(done) > 0 {
		item := done[0]
		return "用 10 分钟闭卷复述最近完成的任务，再回看原计划核对遗漏\n" + item.Step.Task + "\n原计划 /progress " + item.Ref.Plan
	}
	return "完成一个步骤后，这里会根据你的进度推荐复习内容。可先用 /plan 安排学习。"
}

func (b *bot) carry(now time.Time) string {
	open, _ := b.learning(now)
	if len(open) == 0 {
		return "当前项目没有到期的未完成任务。"
	}
	if b.planCapacityReached(now) {
		return "当前有效草稿和待归档记录已满，请先处理 /plans 中的计划。"
	}
	run := planner.NewRun(b.Project, now)
	run.Date = now.In(china).AddDate(0, 0, 1).Format(time.DateOnly)
	run.Title = "学习任务顺延"
	run.Status = planner.Draft
	run.Trace = []string{"根据未完成任务生成"}
	var total int
	for _, item := range open {
		if len(run.Steps) == 6 || total+item.Step.Minutes > 720 {
			break
		}
		run.Steps = append(run.Steps, item.Step)
		run.Carry = append(run.Carry, planner.StepRef{Plan: item.Ref.Plan, Step: item.Ref.Step})
		total += item.Step.Minutes
	}
	if !run.Document.Valid() {
		return "顺延草稿未通过校验。"
	}
	b.record(run, now)
	return preview(run, now)
}

func (b *bot) planCapacityReached(now time.Time) bool {
	n := 0
	for _, p := range b.Plans {
		if p.Archive == planner.Waiting || p.Status == planner.Draft && now.Sub(p.Created) < 24*time.Hour {
			n++
		}
	}
	return n >= 40
}
