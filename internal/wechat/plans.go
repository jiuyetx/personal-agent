package wechat

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"personal-agent/internal/analytics"
	"personal-agent/internal/chat"
	"personal-agent/internal/learning"
	"personal-agent/internal/observe"
	"personal-agent/internal/planner"
	"personal-agent/internal/policy"
)

// Explicit planning requests take priority over single reminder parsing.
func planRequest(line string) (string, bool) {
	if line == "/plan" || strings.HasPrefix(line, "/plan ") {
		return strings.TrimSpace(strings.TrimPrefix(line, "/plan")), true
	}
	q := strings.TrimSpace(strings.TrimPrefix(line, "/agent "))
	if strings.HasPrefix(q, "/") || !strings.Contains(q, "计划") {
		return "", false
	}
	for _, word := range []string{"安排", "制定", "制订", "规划", "生成", "帮我做", "帮我列"} {
		if strings.Contains(q, word) {
			return q, true
		}
	}
	return "", false
}

// Resolve only one unambiguous wall clock in the owner's original text.
var planClock = regexp.MustCompile(`(早上|上午|中午|下午|晚上|凌晨)?([0-9零一二两三四五六七八九十]{1,3})(点|时|:|：)(半|[0-9零一二三四五六七八九十]{1,3}分?)?`)

func planTime(goal, date string) time.Time {
	if !strings.Contains(goal, "提醒") || strings.Contains(goal, "不提醒") || strings.Contains(goal, "不要提醒") || strings.Contains(goal, "不用提醒") || strings.Contains(goal, "每天") {
		return time.Time{}
	}
	match := planClock.FindAllString(goal, -1)
	if len(match) != 1 {
		return time.Time{}
	}
	day, e := time.ParseInLocation(time.DateOnly, date, china)
	if e != nil {
		return time.Time{}
	}
	result, ok := natural("每天"+match[0]+"提醒我计划", day)
	if !ok || !strings.HasPrefix(result, "/daily ") {
		return time.Time{}
	}
	t, e := time.ParseInLocation("2006-01-02 15:04", date+" "+strings.Fields(result)[1], china)
	if e != nil {
		return time.Time{}
	}
	return t
}
func summary(r planner.Run, now time.Time) string {
	status := r.Status
	if r.Status == planner.Draft && now.Sub(r.Created) >= 24*time.Hour {
		status = "已过期"
	}
	if r.ReminderID != 0 {
		status += fmt.Sprintf(" · 已创建提醒 #%d", r.ReminderID)
	}
	if r.Archive != "" {
		status += " · " + r.Archive
	}
	title := r.Title
	if title == "" {
		title = "计划"
	}
	return fmt.Sprintf("%s · %s · %s · %s", r.ID, r.Date, title, status)
}
func preview(r planner.Run, now time.Time) string {
	var b strings.Builder
	fmt.Fprintln(&b, summary(r, now))
	if len(r.ApprovalVersion) >= 12 {
		fmt.Fprintln(&b, "草稿版本", r.ApprovalVersion[:12])
	}
	if r.Topic != "" {
		fmt.Fprintln(&b, "主题", r.Topic)
	}
	if r.Status == planner.Failed {
		return b.String() + "未执行任何写入，请重新发送目标。"
	}
	fmt.Fprintln(&b, strings.TrimPrefix(r.Text(), r.Date+" · "+r.Title+"\n"))
	labels := strings.NewReplacer("search_memory", "查记忆", "search_notes", "查笔记", "compose", "生成计划")
	fmt.Fprintln(&b, "执行记录", labels.Replace(strings.Join(r.Trace, " → ")))
	if r.Archive == planner.Filed {
		fmt.Fprintln(&b, planner.Folder+"/"+r.Filename())
	}
	if r.Status != planner.Draft || now.Sub(r.Created) >= 24*time.Hour {
		if trackable(&r) {
			fmt.Fprintln(&b, "查看完成情况 /progress "+r.ID)
		}
		return b.String()
	}
	fmt.Fprintln(&b, "尚未设置提醒或归档。生成后 24 小时内任选一项确认。")
	if r.Reminder.After(now) {
		fmt.Fprintf(&b, "提醒时间 %s 北京时间\n", r.Reminder.In(china).Format("2006-01-02 15:04"))
		fmt.Fprintf(&b, "提醒并归档 /approve %s both\n仅提醒 /approve %s remind\n", r.ID, r.ID)
	} else {
		fmt.Fprintln(&b, "未设置提醒时间。需要提醒时请重新指定单个时间，例如明天上午九点提醒我。")
	}
	fmt.Fprintf(&b, "仅跟踪进度 /approve %s track\n", r.ID)
	fmt.Fprintf(&b, "仅归档到 Obsidian /approve %s archive\n放弃 /reject %s", r.ID, r.ID)
	return b.String()
}

// A theme is supplied by the owner before plan generation. It is not taken
// from model output and must be a single label.
func planTopic(goal string) (label, prompt string, ok bool) {
	goal = strings.TrimSpace(goal)
	if !strings.HasPrefix(goal, "#") {
		return "", goal, goal != ""
	}
	fields := strings.Fields(goal)
	if len(fields) < 2 {
		return "", "", false
	}
	label, ok = analytics.Topic(strings.TrimPrefix(fields[0], "#"))
	return label, strings.TrimSpace(strings.TrimPrefix(goal, fields[0])), ok && label != analytics.Untagged
}

func (b *bot) generate(ctx context.Context, goal string, now time.Time) (planner.Run, string) {
	topic, goal, ok := planTopic(goal)
	if !ok {
		r := planner.NewRun(b.Project, now)
		r.Status = planner.Failed
		return r, "主题需用 /plan #Go 学习目标 的格式。"
	}
	r, e := b.app.Plan(ctx, goal, now)
	r.Topic = topic
	if e != nil {
		observe.Fail(ctx)
		msg := "规划失败，未创建提醒或笔记，请检查模型和检索服务。"
		if errors.Is(e, chat.Offline) || errors.Is(e, chat.NotReady) {
			msg = e.Error()
		}
		return r, msg + " 记录 " + r.ID
	}
	r.Reminder = planTime(goal, r.Date)
	r.ApprovalVersion = approvalVersion(r)
	return r, preview(r, time.Now())
}

// Keep forty settled plans and retain every plan that still has work to do.
func (b *bot) record(r planner.Run, now time.Time) {
	b.Plans = append(b.Plans, r)
	retained := make([]planner.Run, 0, len(b.Plans))
	settled := 0
	for i := len(b.Plans) - 1; i >= 0; i-- {
		old := b.Plans[i]
		required := old.Archive == planner.Waiting || old.Status == planner.Draft && now.Sub(old.Created) < 24*time.Hour || hasOpenSteps(&old)
		if !required {
			settled++
			if settled > 40 {
				continue
			}
		}
		retained = append(retained, old)
	}
	slices.Reverse(retained)
	b.Plans = retained
}

func (b *bot) workflowCommand(line string, now time.Time) (string, bool) {
	if isCoachSkip(line) {
		return b.skipCoach(line, now), true
	}
	if isCoachChoice(line) {
		return b.chooseCoach(line, now), true
	}
	if reply, ok := b.digestCommand(line, now); ok {
		return reply, true
	}
	if reply, ok := b.progressCommand(line, now); ok {
		return reply, true
	}
	return b.planCommand(line, now)
}
func (b *bot) planCommand(line string, now time.Time) (string, bool) {
	parts := strings.Fields(line)
	if len(parts) == 0 {
		return "", false
	}
	cmd := parts[0]
	switch cmd {
	case "/plans":
		var rows []string
		for i := len(b.Plans) - 1; i >= 0 && len(rows) < 10; i-- {
			r := b.Plans[i]
			if r.Project == b.Project {
				rows = append(rows, summary(r, now))
			}
		}
		if len(rows) == 0 {
			return "当前项目没有计划记录。", true
		}
		return strings.Join(rows, "\n") + "\n查看详情 /plan-info 编号", true
	case "/plan-info", "/approve", "/reject":
	default:
		return "", false
	}
	if len(parts) < 2 {
		return "请输入计划编号，用 /plans 查看。", true
	}
	for i := range b.Plans {
		r := &b.Plans[i]
		if r.ID != parts[1] || r.Project != b.Project {
			continue
		}
		if cmd == "/plan-info" {
			return preview(*r, now), true
		}
		if r.Status != planner.Draft || now.Sub(r.Created) >= 24*time.Hour {
			return summary(*r, now), true
		}
		if cmd == "/reject" && len(parts) == 2 {
			r.Status = planner.Rejected
			if !r.CoachShownAt.IsZero() {
				b.usage().Rejected++
			}
			return summary(*r, now), true
		}
		if cmd != "/approve" || len(parts) != 3 || !r.Document.Valid() {
			return "确认格式 /approve 编号 track、archive、remind 或 both", true
		}
		if r.Coach && b.CoachSettings[b.Project].Disabled {
			return coachDisabled, true
		}
		if (r.Coach && r.ApprovalVersion == "") || (r.ApprovalVersion != "" && r.ApprovalVersion != approvalVersion(*r)) {
			return "草稿版本已变化或无法核对，请重新生成后确认。", true
		}
		if r.Coach && !b.coachSourcesCurrent(r, now) {
			return staleReview, true
		}
		action := parts[2]
		remind, archive := action == "remind" || action == "both", action == "archive" || action == "both"
		if !remind && !archive && action != "track" {
			return "请指定 track、archive、remind 或 both。", true
		}
		if len(r.Carry) != 0 && len(r.Carry) != len(r.Steps) {
			return "顺延草稿已失效，请重新发送 /carry。", true
		}
		sources := make(map[planner.StepRef]bool, len(r.Carry))
		for _, step := range r.Carry {
			source := b.planByID(step.Plan)
			if source == nil || source.ID == r.ID || source.Date >= r.Date || sources[step] || !trackable(source) || step.Step < 1 || step.Step > len(source.Steps) {
				return "原任务已不可用，请重新发送 /carry。", true
			}
			sources[step] = true
			if progress := progressState(source, step.Step); !progress.CompletedAt.IsZero() || progress.MovedTo != "" {
				return "原任务状态已更新，请重新发送 /carry。", true
			}
		}
		// Check all capabilities before applying any part of a composite approval.
		if !b.planAllowed("plan.track", policy.Confirm) ||
			(archive && !b.planAllowed("plan.archive", policy.Confirm)) {
			return "计划权限已变更，未执行。", true
		}
		if remind {
			if !b.planAllowed(createReminder, policy.Write) {
				return "提醒创建工具已停用，未执行。可以仅跟踪进度或归档。", true
			}
			if !r.Reminder.After(now) {
				return "未指定时间或提醒已过期，未执行。可以仅归档或重新生成。", true
			}
			if len(b.Tasks) >= 100 {
				return "提醒已满，未执行。", true
			}
			b.Serial++
			b.Tasks = append(b.Tasks, task{ID: b.Serial, At: r.Reminder, Text: r.Title + " · /plan-info " + r.ID})
			r.ReminderID = b.Serial
		}
		if archive {
			r.Archive = planner.Waiting
		}
		for i, step := range r.Carry {
			from := b.planByID(step.Plan)
			if from.Moved == nil {
				from.Moved = make(map[int]string)
			}
			from.Moved[step.Step] = r.ID
			if practice, ok := from.Practice[step.Step]; ok {
				if r.Practice == nil {
					r.Practice = make(map[int]planner.Practice)
				}
				r.Practice[i+1] = practice
			}
			to := learning.StepRef{PlanID: r.ID, Step: i + 1}
			b.recordLearning(learning.Event{Kind: learning.Carried, Step: learning.StepRef{PlanID: from.ID, Step: step.Step},
				DueDate: r.Date, Next: &to}, now)
		}
		if len(r.Carry) == 0 {
			for i := range r.Steps {
				b.recordLearning(learning.Event{Kind: learning.Confirmed, Step: learning.StepRef{PlanID: r.ID, Step: i + 1},
					DueDate: r.Date, Topic: r.Topic, PlannedMinutes: r.Steps[i].Minutes}, now)
			}
		}
		r.Status = planner.Approved
		if !r.CoachShownAt.IsZero() {
			u := b.usage()
			u.Approved++
			u.ConfirmationSeconds += int64(max(0, now.Sub(r.CoachShownAt)) / time.Second)
		}
		r.Trace = append(r.Trace, now.In(china).Format("01-02 15:04")+" "+action)
		return summary(*r, now) + "\n用 /plan-info " + r.ID + " 查看状态。", true
	}
	return "当前项目未找到该计划。", true
}

type receipt struct {
	id  string
	err error
}

// Only called for a validated /approve command or an approved outbox item.
func (b *bot) planAllowed(tool string, risk policy.Risk) bool {
	subject := b.toolScope().Owner
	owner := b.Actions.Owner
	if owner == "" {
		// Older snapshots predate the ledger. Bind them to the authenticated bot.
		owner = subject
	}
	return policy.Evaluate(b.inboundTrace, policy.Request{
		Subject: subject, Owner: owner, Channel: policy.Personal, Tool: tool,
		Risk: risk, Mode: b.Actions.Mode(tool), Approved: true,
	}).Effect == policy.Allow
}

// Archive writes are dispatched only after the event loop has committed approval.
func (b *bot) nextArchive(now time.Time) (planner.Document, bool) {
	for _, r := range b.Plans {
		if r.Status == planner.Approved && r.Archive == planner.Waiting && !r.Next.After(now) && b.planAllowed("plan.archive", policy.Confirm) {
			return r.Document, true
		}
	}
	return planner.Document{}, false
}
func (b *bot) completeArchive(v receipt, now time.Time) {
	for i := range b.Plans {
		r := &b.Plans[i]
		if r.ID != v.id || r.Archive != planner.Waiting {
			continue
		}
		r.Attempts++
		switch {
		case v.err == nil:
			r.Archive = planner.Filed
		case errors.Is(v.err, planner.ErrConflict):
			r.Archive = planner.Conflict
		default:
			r.Next = now.Add(min(time.Hour, time.Second*time.Duration(1<<min(r.Attempts, 12))))
			return
		}
		r.Trace = append(r.Trace, fmt.Sprintf("%s %s（尝试 %d 次）", now.In(china).Format("01-02 15:04"), r.Archive, r.Attempts))
		return
	}
}

// planInfoRoutes registers the plan/workflow lookup commands answered by
// workflowCommand (plans, plan details, progress views).
func planInfoRoutes() []routeHandler {
	return []routeHandler{func(r *routeRequest) (bool, error) {
		reply, handled := r.b.workflowCommand(r.line, r.now)
		if !handled {
			return false, nil
		}
		r.b.queue(reply, r.in.Token)
		return true, r.b.save()
	}}
}

// planRoutes rewrites planning requests into "/plan <goal>" lines. Invalid or
// over-capacity requests are answered directly; local deployments generate
// synchronously, while cloud deployments fall through so the rewritten line is
// enqueued as a job.
func planRoutes() []routeHandler {
	return []routeHandler{func(r *routeRequest) (bool, error) {
		b := r.b
		goal, planning := planRequest(r.line)
		if !planning {
			return false, nil
		}
		if _, _, ok := planTopic(goal); !ok || len([]rune(goal)) > 1200 {
			b.queue("用法 /plan 目标，或 /plan #Go 学习目标（1–1200 字）", r.in.Token)
			return true, b.save()
		}
		if b.planCapacityReached(r.now) {
			b.queue("请先处理已有草稿和待归档计划。", r.in.Token)
			return true, b.save()
		}
		r.line = "/plan " + goal
		if b.cloud == nil {
			run, answer := b.generate(r.ctx, goal, r.now)
			b.record(run, r.now)
			b.queue(answer, r.in.Token)
			return true, b.save()
		}
		return false, nil
	}}
}
