package learning

import (
	"fmt"
	"strings"
	"time"
)

type Report struct {
	Scope
	Start, End, AsOf, CapturedAt               time.Time // End is exclusive.
	ObservedSteps                              int
	Due, OnTime                                int
	Completed, Late                            int
	PlannedMinutes, PlannedCount               int
	ActualMinutes, TimedCount                  int
	Carried, Carries                           int
	ImportedDue, ImportedDone, ImportedUndated int
}

// WeeklyReport selects the Monday–Sunday cohort by original due date. Late
// completions are counted up to asOf, including after the end of the week.
func WeeklyReport(events []Event, scope Scope, week, asOf time.Time) (Report, error) {
	states, err := Replay(events, scope, asOf)
	if err != nil {
		return Report{}, err
	}
	return ReportFromStates(states, scope, week, asOf), nil
}

// ReportFromStates projects a reconciled event replay without replaying again.
func ReportFromStates(states map[StepRef]StepState, scope Scope, week, asOf time.Time) Report {
	start := WeekStart(week)
	r := Report{Scope: scope, Start: start, End: start.AddDate(0, 0, 7), AsOf: asOf.In(beijing), ObservedSteps: len(states)}
	for _, s := range states {
		if s.Imported && s.OriginalDeadline.IsZero() {
			r.ImportedUndated++
			continue
		}
		if !s.DueIn(r.Start, r.End, r.AsOf) {
			continue
		}
		if s.Imported {
			r.ImportedDue++
			if !s.CompletedAt.IsZero() {
				r.ImportedDone++
			}
			continue
		}
		r.Due++
		if s.PlannedMinutes > 0 {
			r.PlannedMinutes += s.PlannedMinutes
			r.PlannedCount++
		}
		if s.OnTime {
			r.OnTime++
		}
		if !s.CompletedAt.IsZero() {
			r.Completed++
			if s.ActualMinutes > 0 {
				r.ActualMinutes += s.ActualMinutes
				r.TimedCount++
			}
			if !s.CompletedAt.Before(s.OriginalDeadline) {
				r.Late++
			}
		}
		if s.CarryCount > 0 {
			r.Carried++
			r.Carries += s.CarryCount
		}
	}
	return r
}

func WeekStart(at time.Time) time.Time {
	year, month, day := at.In(beijing).Date()
	date := time.Date(year, month, day, 0, 0, 0, 0, beijing)
	return date.AddDate(0, 0, -(int(date.Weekday())+6)%7)
}

// DueIn uses the original due day. Its deadline is the following midnight.
func (s StepState) DueIn(start, end, asOf time.Time) bool {
	return s.OriginalDeadline.After(start) && !s.OriginalDeadline.After(end) && !s.OriginalDeadline.After(asOf)
}

func (r Report) String() string {
	project := r.Project
	if project == "" {
		project = "默认项目"
	}
	var out strings.Builder
	fmt.Fprintf(&out, "学习周报 · %s\n%s 至 %s（北京时间）\n观察截止 %s\n",
		project, r.Start.Format(time.DateOnly), r.End.AddDate(0, 0, -1).Format(time.DateOnly), r.AsOf.Format(time.DateTime))
	if r.Due == 0 {
		if r.ObservedSteps == 0 {
			fmt.Fprintln(&out, "该范围无可重放的学习记录。")
		}
		fmt.Fprintln(&out, "该周无已到期的完整事件任务，完成率和顺延率暂无数据。")
	} else {
		rate := func(n int) float64 { return 100 * float64(n) / float64(r.Due) }
		fmt.Fprintf(&out, "已到期 %d 项\n原截止前完成 %d/%d（%.1f%%）\n截至观察时已完成 %d/%d（%.1f%%），其中逾期补完 %d 项\n曾顺延 %d/%d（%.1f%%），共顺延 %d 次\n",
			r.Due, r.OnTime, r.Due, rate(r.OnTime), r.Completed, r.Due, rate(r.Completed), r.Late,
			r.Carried, r.Due, rate(r.Carried), r.Carries)
		fmt.Fprintf(&out, "计划用时%s，实际用时%s。\n",
			minutesSummary(r.PlannedMinutes, r.PlannedCount, r.Due),
			minutesSummary(r.ActualMinutes, r.TimedCount, r.Completed))
	}
	if r.ImportedDue > 0 {
		fmt.Fprintf(&out, "旧计划快照 · 该周到期 %d 项，截至观察时已完成 %d 项。历史事件不全，单列统计。\n", r.ImportedDue, r.ImportedDone)
	}
	if r.ImportedUndated > 0 {
		fmt.Fprintf(&out, "还有 %d 项旧任务的首次到期日未知，无法归入周报。\n", r.ImportedUndated)
	}
	if !r.CapturedAt.IsZero() {
		fmt.Fprintf(&out, "微信事件采集起点 %s（北京时间）。采集前的历史可能不完整。\n",
			r.CapturedAt.In(beijing).Format(time.DateTime))
	} else {
		fmt.Fprintln(&out, "统计范围仅覆盖输入事件。")
	}
	return out.String()
}

func minutesSummary(minutes, known, total int) string {
	if known == 0 {
		return "未知"
	}
	if known < total {
		return fmt.Sprintf("已记录 %d 分钟（%d/%d 项，其余未知）", minutes, known, total)
	}
	return fmt.Sprintf(" %d 分钟（%d 项）", minutes, known)
}
