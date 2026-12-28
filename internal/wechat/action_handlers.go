package wechat

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"personal-agent/internal/tools"
)

const (
	listReminders  = "reminder.list"
	createReminder = "reminder.create"
	cancelReminder = "reminder.cancel"
	moveReminder   = "reminder.move"
	setDigest      = "digest.set"
)

// Each handler closes over the transaction's private snapshot. No network,
// arbitrary paths, subprocesses or credentials are exposed to a tool call.
func (b *bot) actionCatalog() (*tools.Catalog, error) {
	id := tools.Field{MaxRunes: 18}
	clock := tools.Field{MaxRunes: 5}
	defs := append([]tools.Definition{
		tools.Definition{Name: listReminders, Version: 1, Risk: tools.Query, Hint: "查看提醒 {}", Read: func(tools.Arguments) string {
			var out strings.Builder
			for _, t := range b.Tasks {
				fmt.Fprintln(&out, t)
			}
			if out.Len() == 0 {
				return "暂无提醒"
			}
			return out.String()
		}},
		tools.Definition{Name: createReminder, Version: 1, Risk: tools.Personal,
			Hint:   `创建提醒 {"after":"10m","text":"休息"} 或 {"daily":"08:30","text":"读书"}`,
			Fields: map[string]tools.Field{"after": {MaxRunes: 40, Optional: true}, "daily": {MaxRunes: 5, Optional: true}, "text": {MaxRunes: 500}}, Prepare: b.prepareReminder},
		tools.Definition{Name: cancelReminder, Version: 1, Risk: tools.Personal,
			Hint: `取消提醒 {"id":"1"}`, Fields: map[string]tools.Field{"id": id}, Prepare: b.prepareCancel},
		tools.Definition{Name: moveReminder, Version: 1, Risk: tools.Confirm,
			Hint:   `调整一次性提醒 {"id":"1","at":"YYYY-MM-DD HH:MM"}`,
			Fields: map[string]tools.Field{"id": id, "at": {MaxRunes: 16}}, Prepare: b.prepareMove},
		tools.Definition{Name: setDigest, Version: 1, Risk: tools.Personal,
			Hint:   `设置每日简报 {"morning":"08:30","evening":"21:00"}`,
			Fields: map[string]tools.Field{"morning": clock, "evening": clock}, Prepare: b.prepareDigest},
	}, b.scheduleCatalog()...)
	return tools.NewCatalog(defs...)
}

func (b *bot) prepareReminder(a tools.Arguments, created, now time.Time) (tools.Change, string) {
	if len(b.Tasks) >= 100 {
		return tools.Change{}, "提醒已满，最多 100 个任务。"
	}
	if len(a) != 2 {
		return tools.Change{}, "请指定 after 或 daily 中的一项。"
	}
	created = created.In(china)
	t := task{Text: a["text"], Daily: a["daily"] != ""}
	if t.Daily {
		clock, err := time.Parse("15:04", a["daily"])
		if err != nil {
			return tools.Change{}, "用法 /daily 08:30 读书"
		}
		t.At = time.Date(created.Year(), created.Month(), created.Day(), clock.Hour(), clock.Minute(), 0, 0, china)
		if !t.At.After(created) {
			t.At = t.At.Add(24 * time.Hour)
		}
	} else {
		d, err := time.ParseDuration(a["after"])
		if err != nil || d < time.Second || d > 365*24*time.Hour {
			return tools.Change{}, "用法 /remind 10m 休息（1 秒至 365 天）"
		}
		t.At = created.Add(d)
	}
	if !t.At.After(now) {
		return tools.Change{}, "提醒时间已过。"
	}
	preview := "创建一次性提醒"
	if t.Daily {
		preview = "创建每日提醒，首次"
	}
	return tools.Change{ValidUntil: t.At, Preview: fmt.Sprintf("%s %s 北京时间\n内容 %s", preview, t.At.Format(time.DateTime), t.Text),
		Revision: t.At.UTC().Format(time.RFC3339Nano),
		Apply: func() string {
			b.Serial++
			t.ID = b.Serial
			b.Tasks = append(b.Tasks, t)
			return "已设置 " + t.String()
		}}, ""
}

func (b *bot) findReminder(raw string) (int, task) {
	for i, t := range b.Tasks {
		if strconv.Itoa(t.ID) == raw {
			return i, t
		}
	}
	return -1, task{}
}

func (b *bot) prepareCancel(a tools.Arguments, _, _ time.Time) (tools.Change, string) {
	i, t := b.findReminder(a["id"])
	if i < 0 {
		return tools.Change{}, "未找到提醒，请查看 /reminders"
	}
	return tools.Change{ValidUntil: t.At, Preview: "取消提醒 " + t.String(), Revision: t.At.UTC().Format(time.RFC3339Nano), Apply: func() string {
		b.Tasks = append(b.Tasks[:i], b.Tasks[i+1:]...)
		return "已取消提醒 " + a["id"]
	}}, ""
}

func (b *bot) prepareMove(a tools.Arguments, _, now time.Time) (tools.Change, string) {
	i, t := b.findReminder(a["id"])
	if i < 0 || t.Daily {
		return tools.Change{}, "请选择现有的一次性提醒。"
	}
	at, err := time.ParseInLocation("2006-01-02 15:04", a["at"], china)
	if err != nil || !at.After(now) || at.Sub(now) > 365*24*time.Hour || !t.At.After(now) {
		return tools.Change{}, "请在原提醒到期前指定未来一年内的北京时间。"
	}
	deadline := t.At
	if at.Before(deadline) {
		deadline = at
	}
	return tools.Change{ValidUntil: deadline, Preview: "调整提醒 " + t.String() + "\n改至 " + a["at"] + " 北京时间", Revision: t.At.UTC().Format(time.RFC3339Nano),
		Apply: func() string { b.Tasks[i].At = at; return "已调整 " + b.Tasks[i].String() }}, ""
}

func (b *bot) prepareDigest(a tools.Arguments, _, _ time.Time) (tools.Change, string) {
	m, okM := digestTime(a["morning"])
	e, okE := digestTime(a["evening"])
	if !okM || !okE || m >= e {
		return tools.Change{}, "请输入从早到晚的两个北京时间，例如 /digest on 08:30 21:00。"
	}
	rev, _ := json.Marshal([]string{b.Digest.Morning, b.Digest.Evening, b.Digest.Project})
	return tools.Change{Preview: fmt.Sprintf("设置每天 %s 晨报、%s 复盘（北京时间）\n范围 %s，将替换原推送设置。", m, e, digestScope(b.Project)),
		Revision: string(rev), Apply: func() string {
			b.Digest.Morning, b.Digest.Evening, b.Digest.Project = m, e, b.Project
			return "微信推送已开启。北京时间 " + m + " 晨报，" + e + " 复盘。项目范围 " + digestScope(b.Project) + "。"
		}}, ""
}
