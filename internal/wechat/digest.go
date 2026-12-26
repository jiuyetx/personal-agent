package wechat

import (
	"context"
	"fmt"
	"strings"
	"time"

	"personal-agent/internal/planner"
)

type digestSettings struct {
	Morning, Evening, Project string
	MorningDay, EveningDay    string
	AuditAt                   time.Time `json:",omitzero"`
	Audit                     string
}

func (b *bot) digestCommand(line string, now time.Time) (string, bool) {
	args := strings.Fields(line)
	if len(args) == 0 {
		return "", false
	}
	switch args[0] {
	case "/brief":
		return b.dailyReport(now, false), true
	case "/review-day":
		return b.dailyReport(now, true), true
	case "/memory-check":
		if b.Digest.Audit == "" {
			return "首次检查完成后可在此查看记忆结果。", true
		}
		return b.Digest.AuditAt.In(china).Format("2006-01-02 15:04") + " 北京时间\n" + b.Digest.Audit, true
	case "/digest":
	default:
		return "", false
	}
	d := &b.Digest
	if len(args) == 2 && args[1] == "off" {
		d.Morning, d.Evening = "", ""
		return "已关闭晨报与晚间复盘。", true
	}
	if len(args) == 4 && args[1] == "on" {
		morning, mOK := digestTime(args[2])
		evening, eOK := digestTime(args[3])
		if !mOK || !eOK || morning >= evening {
			return "请输入从早到晚的两个北京时间，例如 /digest on 08:30 21:00。", true
		}
		d.Morning, d.Evening, d.Project = morning, evening, b.Project
		return "微信推送已开启。北京时间 " + morning + " 晨报，" + evening + " 复盘。项目范围 " + digestScope(d.Project) + "。", true
	}
	if len(args) == 1 || len(args) == 2 && args[1] == "status" {
		if d.Morning != "" {
			return "已开启，北京时间 " + d.Morning + " 晨报，" + d.Evening + " 复盘。项目范围 " + digestScope(d.Project) + "。\n关闭 /digest off", true
		}
		return "尚未开启微信定时推送。发送 /digest on 08:30 21:00 设置晨报和复盘时间。", true
	}
	return "用法 /digest on 08:30 21:00、/digest off 或 /digest status", true
}

func digestTime(raw string) (string, bool) {
	parsed, err := time.Parse("15:04", raw)
	if err != nil || len(raw) != 5 {
		return "", false
	}
	return parsed.Format("15:04"), true
}

func digestScope(project string) string {
	if project == "" {
		return "全局计划"
	}
	return project
}

func (b *bot) dailyReport(now time.Time, evening bool) string {
	day := now.In(china).Format(time.DateOnly)
	title := "晨报"
	if evening {
		title = "晚间复盘"
	}
	open, done := b.learning(now)
	var out strings.Builder
	fmt.Fprintf(&out, "%s · %s · %s\n", day, title, digestScope(b.Project))
	if evening {
		today := 0
		for _, item := range done {
			if item.Finished.In(china).Format(time.DateOnly) == day {
				today++
			}
		}
		fmt.Fprintf(&out, "今天完成 %d 项 · 截至今天待完成 %d 项\n", today, len(open))
		if len(open) > 0 {
			fmt.Fprintln(&out, "可发送 /carry 生成明日顺延草稿。")
		}
	} else {
		for _, p := range b.Plans {
			if p.Project == b.Project && p.Date == day && p.Status == planner.Approved {
				fmt.Fprintf(&out, "- %s · /progress %s\n", p.Title, p.ID)
			}
		}
		fmt.Fprintf(&out, "截至今天待完成 %d 项\n", len(open))
	}
	fmt.Fprintln(&out, b.recommend(now))
	if review := b.retestReminder(now); review != "" {
		fmt.Fprintln(&out, review)
	}
	if evening && b.Digest.Audit != "" && b.Digest.AuditAt.In(china).Format(time.DateOnly) == day && b.Project == "" {
		fmt.Fprintln(&out, b.Digest.Audit)
	}
	return out.String()
}

// Add the report and record its date in the same persisted state snapshot.
func (b *bot) digestDue(now time.Time) bool {
	d := &b.Digest
	if d.Morning == "" || d.Evening == "" || !b.pushReady() {
		return false
	}
	now = now.In(china)
	date, clock := now.Format(time.DateOnly), now.Format("15:04")
	evening := clock >= d.Evening
	if !evening && clock < d.Morning {
		return false
	}
	last := &d.MorningDay
	if evening {
		last = &d.EveningDay
	}
	if *last >= date {
		return false
	}
	snapshot := *b
	snapshot.Project = d.Project
	if b.qualityEnabled && !b.evaluationReady(context.Background(), d.Project, now) {
		b.queue(evaluationHeld, b.Token)
	} else {
		b.queue(snapshot.dailyReport(now, evening), b.Token)
	}
	*last = date
	return true
}
