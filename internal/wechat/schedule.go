package wechat

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"personal-agent/internal/chat"
	"personal-agent/internal/schedule"
	"personal-agent/internal/tools"
)

const (
	listSchedules   = "schedule.list"
	createSchedule  = "schedule.create"
	cancelSchedule  = "schedule.cancel"
	pauseSchedule   = "schedule.pause"
	resumeSchedule  = "schedule.resume"
	maxCronTasks    = 50
	maxCronKeep     = 200
	cronPromptLimit = 1000
)

// cronResult reports one finished prompt task back to the event loop, which
// owns all state mutation and outbox writes.
type cronResult struct {
	id   string
	text string
	err  error
}

// The catalog definitions are host-owned transitions over the locked state
// snapshot, exactly like the reminder tools. schedule.create is Personal so
// an explicit owner command runs without a preview round-trip; a model
// proposal would still need approval.
func (b *bot) scheduleCatalog() []tools.Definition {
	id := tools.Field{MaxRunes: 12}
	return []tools.Definition{
		tools.Definition{Name: listSchedules, Version: 1, Risk: tools.Query,
			Hint: "查看定时任务 {}", Read: func(tools.Arguments) string { return b.describeSchedules() }},
		tools.Definition{Name: createSchedule, Version: 1, Risk: tools.Personal,
			Hint: `创建定时任务 {"kind":"reminder|prompt","when":"...","text":"..."}。when 支持 in 30m、once YYYY-MM-DD HH:MM、every 2h、@daily 08:30、@weekdays 08:30、@weekly mon 09:00、@monthly 1 09:00、@hourly 或 cron（分 时 日 月 周）。kind=prompt 到点以你身份执行一轮对话并推送结果`,
			Fields: map[string]tools.Field{
				"kind":  {MaxRunes: 16},
				"when":  {MaxRunes: 128},
				"text":  {MaxRunes: cronPromptLimit},
			}, Prepare: b.prepareScheduleCreate},
		tools.Definition{Name: cancelSchedule, Version: 1, Risk: tools.Personal,
			Hint: `取消定时任务 {"id":"..."}`, Fields: map[string]tools.Field{"id": id}, Prepare: b.prepareScheduleStatus(schedule.Cancelled)},
		tools.Definition{Name: pauseSchedule, Version: 1, Risk: tools.Personal,
			Hint: `暂停定时任务 {"id":"..."}`, Fields: map[string]tools.Field{"id": id}, Prepare: b.prepareScheduleStatus(schedule.Paused)},
		tools.Definition{Name: resumeSchedule, Version: 1, Risk: tools.Personal,
			Hint: `恢复定时任务 {"id":"..."}`, Fields: map[string]tools.Field{"id": id}, Prepare: b.prepareScheduleStatus(schedule.Active)},
	}
}

func (b *bot) describeSchedules() string {
	var out strings.Builder
	active := 0
	for _, t := range b.Crons {
		if t.Active() {
			active++
		}
		status := t.Status
		if status == "" {
			status = schedule.Active
		}
		kind := "提醒"
		if t.Kind == schedule.Prompt {
			kind = "执行"
		}
		next := "-"
		if t.Active() && !t.NextRunAt.IsZero() {
			next = t.NextRunAt.In(china).Format("01-02 15:04")
		}
		text := t.Text
		if r := []rune(text); len(r) > 40 {
			text = string(r[:40]) + "…"
		}
		fmt.Fprintf(&out, "#%s %s %s · %s · 下次 %s\n  %s\n", t.ID, kind, status, t.Spec, next, text)
	}
	if out.Len() == 0 {
		return "暂无定时任务。用法 /schedule <时间表达式> | <提醒内容>，或 /schedule run <表达式> | <要执行的指令>"
	}
	fmt.Fprintf(&out, "共 %d 个进行中，最多 %d 个。/schedule cancel|pause|resume 编号", active, maxCronTasks)
	return out.String()
}

func (b *bot) findSchedule(id string) int {
	for i := range b.Crons {
		if b.Crons[i].ID == id {
			return i
		}
	}
	return -1
}

func scheduleNewID(b *bot) string {
	for {
		id := schedule.NewID()
		if b.findSchedule(id) < 0 {
			return id
		}
	}
}

func (b *bot) prepareScheduleCreate(a tools.Arguments, created, now time.Time) (tools.Change, string) {
	kind := strings.TrimSpace(a["kind"])
	if kind == "" {
		kind = schedule.Reminder
	}
	if !schedule.ValidKind(kind) {
		return tools.Change{}, "kind 只能是 reminder（到点发提醒）或 prompt（到点执行指令）。"
	}
	text := strings.TrimSpace(a["text"])
	if text == "" || utf8.RuneCountInString(text) > cronPromptLimit {
		return tools.Change{}, "内容需要 1–1000 字。"
	}
	active := 0
	for _, t := range b.Crons {
		if t.Active() {
			active++
		}
	}
	if active >= maxCronTasks {
		return tools.Change{}, "定时任务已满，最多 50 个进行中任务。"
	}
	sch, err := schedule.Parse(a["when"], created)
	if err != nil {
		return tools.Change{}, "时间表达式无效：" + err.Error()
	}
	first, ok := sch.First(now)
	if !ok {
		return tools.Change{}, "该时间已过或无法计算下次执行时间。"
	}
	kindLabel := "提醒"
	if kind == schedule.Prompt {
		kindLabel = "执行"
	}
	t := schedule.Task{
		ID: scheduleNewID(b), Kind: kind, Text: text, Project: b.Project,
		Spec: sch.String(), NextRunAt: first.UTC(), Status: schedule.Active,
		CreatedAt: created.UTC(),
	}
	preview := fmt.Sprintf("创建%s定时任务\n首次 %s 北京时间\n周期 %s\n%s %s",
		kindLabel, first.In(china).Format("2006-01-02 15:04"), t.Spec, kindLabel, text)
	return tools.Change{Preview: preview, Revision: first.UTC().Format(time.RFC3339Nano),
		Apply: func() string {
			b.Crons = append(b.Crons, t)
			return fmt.Sprintf("已创建定时任务 #%s，首次 %s 北京时间。/schedule 查看，/schedule cancel %s 取消。",
				t.ID, first.In(china).Format("01-02 15:04"), t.ID)
		}}, ""
}

func (b *bot) prepareScheduleStatus(status string) func(tools.Arguments, time.Time, time.Time) (tools.Change, string) {
	return func(a tools.Arguments, _, now time.Time) (tools.Change, string) {
		i := b.findSchedule(a["id"])
		if i < 0 {
			return tools.Change{}, "未找到定时任务，请 /schedule 查看。"
		}
		t := b.Crons[i]
		verb := map[string]string{schedule.Cancelled: "取消", schedule.Paused: "暂停", schedule.Active: "恢复"}[status]
		if t.Status == status || (status == schedule.Active && t.Active()) {
			return tools.Change{}, fmt.Sprintf("任务 #%s 已经是%s状态。", t.ID, verb)
		}
		if status != schedule.Cancelled && !t.Active() && t.Status != schedule.Paused {
			return tools.Change{}, fmt.Sprintf("任务 #%s 已结束，无法%s。", t.ID, verb)
		}
		preview := fmt.Sprintf("%s定时任务 #%s\n%s · %s\n%s", verb, t.ID, t.Spec, t.Kind, t.Text)
		return tools.Change{Preview: preview, Revision: t.NextRunAt.UTC().Format(time.RFC3339Nano),
			Apply: func() string {
				b.Crons[i].Status = status
				return fmt.Sprintf("已%s任务 #%s。", verb, t.ID)
			}}, ""
	}
}

// runScheduleCommand parses /schedule lines into catalog calls so creation,
// listing and control share the same approval and audit path as /tool.
func (b *bot) runScheduleCommand(s *tools.Session, line string) tools.Reply {
	args := func(m map[string]string) tools.Reply {
		raw, _ := json.Marshal(m)
		return s.Explicit(createSchedule, raw)
	}
	rest := strings.TrimSpace(strings.TrimPrefix(line, "/schedule"))
	if rest == "" || rest == "list" {
		return s.Explicit(listSchedules, []byte("{}"))
	}
	f := strings.Fields(rest)
	if len(f) == 2 && (f[0] == "cancel" || f[0] == "pause" || f[0] == "resume") {
		name := map[string]string{"cancel": cancelSchedule, "pause": pauseSchedule, "resume": resumeSchedule}[f[0]]
		raw, _ := json.Marshal(map[string]string{"id": f[1]})
		return s.Explicit(name, raw)
	}
	kind := schedule.Reminder
	spec := rest
	if f[0] == "run" {
		kind = schedule.Prompt
		spec = strings.TrimSpace(strings.TrimPrefix(rest, "run"))
	}
	when, text, ok := strings.Cut(spec, "|")
	when, text = strings.TrimSpace(when), strings.TrimSpace(text)
	if !ok || when == "" || text == "" {
		return tools.Reply{Text: "用法 /schedule <时间表达式> | <提醒内容>\n执行指令用 /schedule run <表达式> | <问题>\n例如 /schedule @daily 08:30 | 喝水，/schedule run every 2h | 总结今天的笔记"}
	}
	return args(map[string]string{"kind": kind, "when": when, "text": text})
}

// cronDue fires every task whose NextRunAt has passed. It runs on the event
// loop tick; prompt tasks are handed to a single worker so a slow model call
// never blocks inbound messages. Missed slots while offline fire once; the
// next run is always computed forward from the scheduled slot.
func (b *bot) cronDue(ctx context.Context, now time.Time) bool {
	changed := false
	for i := range b.Crons {
		t := &b.Crons[i]
		if !t.Active() || now.Before(t.NextRunAt) {
			continue
		}
		if t.Kind == schedule.Prompt && b.cronBusy {
			continue
		}
		changed = true
		fireAt := t.NextRunAt
		t.LastRunAt = fireAt
		t.Runs++
		sch, err := schedule.ParseStored(t.Spec)
		switch {
		case err != nil:
			t.Status = schedule.Failed
		default:
			if next, ok := sch.Next(fireAt, now); ok {
				t.NextRunAt = next.UTC()
			} else {
				t.Status = schedule.Done
			}
		}
		switch t.Kind {
		case schedule.Reminder:
			b.queue("定时提醒 #"+t.ID+"："+t.Text, b.Token)
		case schedule.Prompt:
			b.cronStart(ctx, *t)
		}
	}
	if len(b.Crons) > maxCronKeep {
		// Retain recent history; drop the oldest finished records first.
		drop := len(b.Crons) - maxCronKeep
		kept := b.Crons[:0]
		for _, t := range b.Crons {
			if drop > 0 && !t.Active() {
				drop--
				continue
			}
			kept = append(kept, t)
		}
		b.Crons = kept
	}
	return changed
}

func (b *bot) cronStart(ctx context.Context, t schedule.Task) {
	if b.cronDone == nil {
		b.cronDone = make(chan cronResult, 1)
	}
	b.cronBusy = true
	go func() {
		c, cancel := context.WithTimeout(ctx, 120*time.Second)
		defer cancel()
		ans, err := b.cronAnswer(c, t)
		b.cronDone <- cronResult{id: t.ID, text: ans, err: err}
	}()
}

// cronAnswer runs the scheduled question in a dedicated session id so it
// cannot race the interactive conversation's optimistic revision.
func (b *bot) cronAnswer(ctx context.Context, t schedule.Task) (string, error) {
	project := t.Project
	if project == "" {
		project = b.Project
	}
	sess := chat.Session{
		Store:   b.app.Session.Store,
		ID:      b.app.Session.ID + "-cron",
		Project: project,
		Model:   b.app.Session.Model,
		Memory:  b.app.Session.Memory,
	}
	return sess.Reply(ctx, t.Text, nil)
}

// cronFinish is called on the event loop when a prompt task completes.
func (b *bot) cronFinish(r cronResult) {
	b.cronBusy = false
	if r.err != nil {
		b.queue("定时任务 "+r.id+" 执行失败，请稍后重试或 /schedule 查看。", b.Token)
		return
	}
	b.queue("定时任务 "+r.id+"：\n"+strings.TrimSpace(r.text), b.Token)
}
