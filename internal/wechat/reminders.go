package wechat

import (
	"fmt"
	"strings"
	"time"
)

var china = time.FixedZone("CST", 8*3600)

type task struct {
	ID    int
	At    time.Time
	Daily bool
	Text  string
}

func (b *bot) schedule(line string, now time.Time) string {
	cmd, arg, _ := strings.Cut(line, " ")
	arg = strings.TrimSpace(arg)
	if cmd == "/reminders" {
		var out strings.Builder
		for _, t := range b.Tasks {
			fmt.Fprintln(&out, t)
		}
		if out.Len() == 0 {
			return "暂无提醒"
		}
		return out.String()
	}
	if cmd == "/cancel" {
		for i, t := range b.Tasks {
			if fmt.Sprint(t.ID) == arg {
				b.Tasks = append(b.Tasks[:i], b.Tasks[i+1:]...)
				return "已取消提醒 " + arg
			}
		}
		return "未找到提醒，请查看 /reminders"
	}
	when, body, _ := strings.Cut(arg, " ")
	body = strings.TrimSpace(body)
	if len(b.Tasks) >= 100 || body == "" || len([]rune(body)) > 500 {
		return "请填写 1–500 字的提醒内容，最多 100 个任务"
	}
	now = now.In(china)
	t := task{ID: b.Serial + 1, Text: body, Daily: cmd == "/daily"}
	if t.Daily {
		clock, e := time.Parse("15:04", when)
		if e != nil {
			return "用法 /daily 08:30 读书"
		}
		t.At = time.Date(now.Year(), now.Month(), now.Day(), clock.Hour(), clock.Minute(), 0, 0, china)
		if !t.At.After(now) {
			t.At = t.At.Add(24 * time.Hour)
		}
	} else {
		d, e := time.ParseDuration(when)
		if e != nil || d < time.Second || d > 365*24*time.Hour {
			return "用法 /remind 10m 休息（1 秒至 365 天）"
		}
		t.At = now.Add(d)
	}
	b.Serial = t.ID
	b.Tasks = append(b.Tasks, t)
	return "已设置 " + t.String()
}
func (t task) String() string {
	when := t.At.In(china).Format("2006-01-02 15:04:05")
	if t.Daily {
		when = "每天 " + t.At.In(china).Format("15:04")
	}
	return fmt.Sprintf("#%d %s %s", t.ID, when, t.Text)
}
func (b *bot) due(now time.Time) bool {
	changed := false
	keep := b.Tasks[:0]
	for _, t := range b.Tasks {
		if !now.Before(t.At) {
			changed = true
			b.queue("提醒："+t.Text, b.Token)
			if !t.Daily {
				continue
			}
			t.At = t.At.Add((now.Sub(t.At)/(24*time.Hour) + 1) * 24 * time.Hour)
		}
		keep = append(keep, t)
	}
	b.Tasks = keep
	return changed
}
