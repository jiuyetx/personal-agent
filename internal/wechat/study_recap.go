package wechat

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"personal-agent/internal/analytics"
	"personal-agent/internal/dataops"
	"personal-agent/internal/learning"
	"personal-agent/internal/orchestrator"
)

// Match complete requests from the authenticated user only. A natural
// language shortcut can retrieve data or propose a plan, never approve it.
var reviewBudget = regexp.MustCompile(`^(?:今晚|今天|现在)(?:只有|有|用)([0-9]{1,3})分钟[,，]?(?:请)?(?:结合(?:我的)?(?:Obsidian)?笔记)?(?:帮我)?安排一次复习(?:[,，]?下周再测)?$`)

func (b *bot) learningShortcut(line string, at time.Time) string {
	if strings.HasPrefix(line, "/") || len([]rune(line)) > 160 || strings.ContainsFunc(line, unicode.IsControl) {
		return line
	}
	q := strings.TrimRight(strings.Join(strings.Fields(line), ""), "。！？!?")
	parts := strings.FieldsFunc(q, func(r rune) bool { return r == '？' || r == '?' })
	isRetest := func(s string) bool {
		return s == "哪些知识点做过题但隔周还答错" || s == "哪些考点隔周还答错" || s == "哪些知识点隔周还答错"
	}
	if isRetest(q) {
		return "/retest"
	}
	if len(parts) == 3 && isRetest(parts[1]) {
		first, err := analytics.Parse(parts[0], at)
		if err == nil && first.CarryView == analytics.RepeatedTasks && first.Start == at.In(china).AddDate(0, 0, -13).Format(time.DateOnly) && first.End == at.In(china).AddDate(0, 0, 1).Format(time.DateOnly) {
			q = parts[2]
		}
	}
	if m := reviewBudget.FindStringSubmatch(q); m != nil {
		return "/coach " + m[1] + " recap"
	}
	scope := learning.Scope{Owner: b.app.Session.ID, Project: b.Project}
	_, err := analytics.Resolve(line, scope, b.LearningQuery, at)
	if err == nil || err == analytics.ErrDifficulty || err == analytics.ErrFollowup || err == analytics.ErrQuery {
		return "/learn ask " + line
	}
	return line
}

// The cloud worker has no live session maps. Use the same reconciled
// snapshot as the recommendation and look up grades at its observation time.
func (b *bot) withStudyRecap(ctx context.Context, scope learning.Scope, at time.Time, text string, guard *reviewCitationGuard, a dataops.Assessment, s state) string {
	start := time.Now()
	var out strings.Builder
	day := at.In(china)
	end := time.Date(day.Year(), day.Month(), day.Day()+1, 0, 0, 0, 0, china)
	from := end.AddDate(0, 0, -14)
	type carried struct {
		id      string
		count   int
		current learning.StepRef
	}
	var repeated []carried
	var due, onTime, moved int
	for ref, step := range a.Roots() {
		if step.Imported || !step.DueIn(from, end, at) {
			continue
		}
		due++
		if step.OnTime {
			onTime++
		}
		if step.CarryCount > 0 {
			moved++
		}
		if step.CarryCount >= 2 {
			repeated = append(repeated, carried{fmt.Sprintf("%s/%d", ref.PlanID, ref.Step), step.CarryCount, step.Current})
		}
	}
	slices.SortFunc(repeated, func(a, b carried) int {
		return cmp.Or(cmp.Compare(b.count, a.count), strings.Compare(a.id, b.id))
	})
	fmt.Fprintf(&out, "近两周 · %s 至 %s · 按首次到期日统计\n", from.Format(time.DateOnly), day.Format(time.DateOnly))
	if due == 0 {
		out.WriteString("暂无已到期的完整事件任务。\n")
	} else {
		fmt.Fprintf(&out, "到期 %d 项，按时完成 %d 项，曾顺延 %d 项，反复顺延 %d 项。\n", due, onTime, moved, len(repeated))
	}
	history := bot{state: s}
	trace := orchestrator.TraceStep{Name: "carry_recap", Outcome: "ok"}
	for _, item := range repeated[:min(len(repeated), 5)] {
		fmt.Fprintf(&out, "原任务 %s · 顺延 %d 次", item.id, item.count)
		if p := history.planByID(item.current.PlanID); p != nil && p.Project == scope.Project && item.current.Step > 0 && item.current.Step <= len(p.Steps) {
			task := []rune(p.Steps[item.current.Step-1].Task)
			fmt.Fprintf(&out, " · %s", string(task[:min(len(task), 60)]))
		}
		out.WriteByte('\n')
		trace.Evidence = append(trace.Evidence, item.id)
	}
	if len(repeated) > 5 {
		out.WriteString("这里只列前 5 项，可发 /learn ask 最近两周哪些任务反复顺延 查看明细。\n")
	}
	trace.Duration = time.Since(start)
	guard.Steps = append(guard.Steps, trace)
	start = time.Now()
	sub, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	summary, err := history.retestSummary(sub, scope, b.db, at)
	grades := orchestrator.TraceStep{Name: "retest_recap", Outcome: orchestrator.TraceOutcome(err), Duration: time.Since(start)}
	switch {
	case err != nil:
		out.WriteString("复测记录暂时无法核实。\n")
	case summary.Paired == 0:
		grades.Outcome = "empty"
		out.WriteString("项目累计暂无可核对的完整复测配对，无法判断隔周错题。\n")
	default:
		fmt.Fprintf(&out, "项目累计可核对 %d 对，隔周仍未通过 %d 项（最多列最近 5 项）。\n", summary.Paired, len(summary.repeated))
		for _, item := range summary.repeated[:min(len(summary.repeated), 5)] {
			fmt.Fprintf(&out, "%s · 原题 %s · 复测 %s\n", item.name, item.original, item.ticket)
			grades.Evidence = append(grades.Evidence, item.original, item.ticket)
		}
	}
	guard.Steps = append(guard.Steps, grades)
	return out.String() + "\n" + text + "\n已有判定并完成练习后，按登记日期发 /retest 换题复测。待复核答卷请先核对，再生成计划。"
}
