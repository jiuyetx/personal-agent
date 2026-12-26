package wechat

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"personal-agent/internal/observe"
	"personal-agent/internal/workflow"
)

const workflowHelp = `个人后台任务（当前项目）
/task review 25m 茶会  选取材料，计时回忆，两分钟后核对
/task watch 10m 24h 茶会  每十分钟检查一次，最多一天
/task list  列出任务
/task status 编号  查看步骤、时间及尝试次数
/task pause 编号  暂停
/task resume 编号  继续
/task cancel 编号  取消
/task retry 编号  从失败步骤重试`

func (b *bot) flowScope() workflow.Scope {
	s := b.toolScope()
	return workflow.Scope{Owner: s.Owner, Project: s.Project}
}

// Commands and worker callbacks share the same snapshot and outbox. Only a
// successful commit replaces live state. A callback can run again on SQL retry.
func (b *bot) changeWorkflow(ctx context.Context, key string, transition func(*bot) bool) error {
	// Collect changes from the final transaction attempt only. A worker with
	// an expired claim must never append a trace or replace a later result.
	changed := make(map[string]bool)
	apply := func(raw []byte) ([]byte, error) {
		clear(changed)
		d := bot{app: b.app, inboundTrace: ctx, state: state{Account: b.Account}}
		if err := d.restoreDatabaseState(raw); err != nil {
			return nil, err
		}
		previous := make(map[string]*observe.Record, len(d.Workflows))
		for _, r := range d.Workflows {
			previous[r.ID] = r.Trace
		}
		if !transition(&d) {
			if key == "" {
				return nil, nil
			}
			return raw, nil
		}
		for _, r := range d.Workflows {
			if r.Trace != nil && r.Trace != previous[r.ID] {
				changed[r.Trace.ID] = true
			}
		}
		return d.state.databaseJSON()
	}
	var next []byte
	var err error
	switch {
	case b.db != nil && key != "":
		next, err = b.db.ApplyWechatTool(ctx, b.app.Session.ID, key, apply)
	case b.db != nil:
		next, err = b.db.AdvanceWorkflow(ctx, b.app.Session.ID, apply)
	default:
		raw, e := b.state.databaseJSON()
		if e != nil {
			return e
		}
		next, err = apply(raw)
		if err == nil && next != nil {
			d := bot{app: b.app, file: b.file, state: state{Account: b.Account}}
			if e = d.restoreDatabaseState(next); e != nil {
				return e
			}
			if e = d.save(); e != nil {
				return e
			}
			b.state = d.state
		}
	}
	if err != nil || next == nil {
		return err
	}
	if b.db != nil {
		if err := b.restoreDatabaseState(next); err != nil {
			return err
		}
	}
	for _, r := range b.Workflows {
		if v := r.Trace; v != nil && changed[v.ID] {
			trace := observe.Resume(ctx, *v)
			// A committed step can succeed while its workflow still waits
			// for dependencies or a notification. Keep the root open then.
			waiting := r.Status == workflow.Active || r.Status == workflow.Paused
			if !waiting {
				waiting = slices.ContainsFunc(b.Pending, func(d delivery) bool {
					return d.TraceID == v.ID || (d.Trace != nil && d.Trace.ID == v.ID)
				})
			}
			if waiting {
				if len(v.Spans) > 0 {
					switch v.Spans[len(v.Spans)-1].Stage {
					case "workflow.select", "workflow.baseline", "workflow.verify", "workflow.recall", "workflow.compare":
						observe.Save(trace, v.Status)
					}
				}
				observe.Save(trace, 0)
			} else {
				observe.Save(trace, v.Status)
			}
		}
	}
	return nil
}

func (b *bot) workflowMessage(ctx context.Context, id, key, line, token string, now time.Time) error {
	scope := b.flowScope()
	return b.changeWorkflow(ctx, key, func(d *bot) bool {
		if slices.Contains(d.Seen, id) {
			return false
		}
		d.markSeen(id, token)
		reply := "项目已变化，请重新发起任务。"
		if scope.Owner != "" && d.flowScope() == scope {
			reply = d.taskCommand(strings.Fields(line), scope, now)
		}
		first := len(d.Pending)
		d.queueGuarded(reply, token, &reviewCitationGuard{Project: scope.Project})
		if n := len(d.Workflows); n > 0 {
			if v := d.Workflows[n-1].Trace; v != nil && v.ID == observe.TraceID(ctx) {
				d.attachTrace(first, v)
			}
		}
		return true
	})
}

func (b *bot) flowByID(scope workflow.Scope, id string) *workflow.Run {
	for i := range b.Workflows {
		r := &b.Workflows[i]
		if r.ID == id && r.Scope == scope {
			return r
		}
	}
	return nil
}

func (b *bot) taskCommand(f []string, scope workflow.Scope, now time.Time) string {
	if len(f) < 2 {
		return workflowHelp
	}
	switch f[1] {
	case "list":
		if len(f) != 2 {
			return workflowHelp
		}
		var rows []string
		for i := len(b.Workflows) - 1; i >= 0; i-- {
			r := b.Workflows[i]
			if r.Scope == scope {
				rows = append(rows, flowSummary(r))
			}
		}
		if len(rows) == 0 {
			return "当前项目没有后台任务。"
		}
		return strings.Join(rows, "\n")
	case "review", "watch":
		return b.createWorkflow(f, scope, now)
	case "status", "pause", "resume", "cancel", "retry":
		if len(f) != 3 {
			return workflowHelp
		}
		r := b.flowByID(scope, f[2])
		if r == nil {
			return "当前项目找不到这项任务。"
		}
		if f[1] == "status" {
			return flowDetails(*r)
		}
		previous := r.Updated
		if !r.Control(f[1], now) {
			return "当前状态不支持这项操作。\n" + flowSummary(*r)
		}
		workflowMark(b.inboundTrace, r, "workflow."+f[1], previous, now, nil, 0)
		if f[1] == "cancel" {
			b.Pending = slices.DeleteFunc(b.Pending, func(d delivery) bool { return d.WorkflowID == r.ID })
		}
		return flowSummary(*r)
	default:
		return workflowHelp
	}
}

func (b *bot) createWorkflow(f []string, scope workflow.Scope, now time.Time) string {
	if len(f) < 4 {
		return workflowHelp
	}
	delay, err := time.ParseDuration(f[2])
	if err != nil || delay < time.Minute || delay > 24*time.Hour {
		return "间隔应在 1m 至 24h 之间。"
	}
	var specs []workflow.Spec
	var q string
	var end time.Time
	if f[1] == "watch" {
		if len(f) < 5 {
			return workflowHelp
		}
		window, err := time.ParseDuration(f[3])
		if err != nil || window <= delay || window > 30*24*time.Hour {
			return "监控时间需长于间隔，最长 720h。"
		}
		end = now.Add(window)
		q = strings.Join(f[4:], " ")
		specs = []workflow.Spec{{Name: "baseline"}, {Name: "compare", Needs: []int{0}, Delay: delay}}
	} else {
		end = now.Add(delay + 24*time.Hour)
		q = strings.Join(f[3:], " ")
		specs = []workflow.Spec{{Name: "select"}, {Name: "recall", Needs: []int{0}, Delay: delay}, {Name: "verify", Needs: []int{1}, Delay: 2 * time.Minute}}
	}
	if utf8.RuneCountInString(q) > 128 || len(strings.Fields(q)) > 16 || !strings.ContainsFunc(q, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) || strings.ContainsFunc(q, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) }) {
		return "请输入有效的检索词，最多 16 个词、128 字。"
	}
	active := 0
	for _, r := range b.Workflows {
		if r.Live() {
			active++
		}
	}
	if active >= 12 {
		return "已达 12 个未结束任务，请先取消不用的任务。"
	}
	r, err := (&flowDispatch{}).executor().New(scope, f[1], q, specs, now, end)
	if err != nil {
		return workflowHelp
	}
	// Never discard a live checkpoint to make room for history.
	for len(b.Workflows) >= 40 {
		i := slices.IndexFunc(b.Workflows, func(r workflow.Run) bool { return !r.Live() })
		if i < 0 {
			return "任务记录已满。"
		}
		b.Workflows = slices.Delete(b.Workflows, i, i+1)
	}
	if v := checkpoint(b.inboundTrace); v != nil {
		v.Source = "workflow"
		r.Trace = v
		workflowMark(b.inboundTrace, &r, "workflow", v.Start, time.Now(), nil, 0)
		r.Trace.Status = 0
	}
	b.Workflows = append(b.Workflows, r)
	return "已加入后台任务\n" + flowSummary(r) + "\n/task status " + r.ID + "\n/task cancel " + r.ID
}

func flowSummary(r workflow.Run) string {
	labels := map[workflow.Status]string{workflow.Active: "执行中", workflow.Paused: "已暂停", workflow.Cancelled: "已取消", workflow.Failed: "失败", workflow.Completed: "已完成", workflow.Expired: "已到期"}
	done := 0
	for _, s := range r.Steps {
		if !s.Finished.IsZero() {
			done++
		}
	}
	kind := "分段复习"
	if r.Kind == "watch" {
		kind = "监控笔记"
	}
	return fmt.Sprintf("%s · %s · %s %d/%d · %s", r.ID, kind, labels[r.Status], done, len(r.Steps), r.Input)
}

func flowDetails(r workflow.Run) string {
	var out strings.Builder
	fmt.Fprintf(&out, "%s\n截止 %s 北京时间", flowSummary(r), r.Deadline.In(china).Format(time.DateTime))
	names := map[string]string{"baseline": "建立基线", "compare": "检查变更", "select": "选择材料", "recall": "闭卷回忆", "verify": "核对摘录"}
	for _, s := range r.Steps {
		state := "等待前置步骤"
		switch {
		case !s.Finished.IsZero():
			state = "完成于 " + s.Finished.In(china).Format(time.DateTime)
		case s.Token != "":
			state = "处理中"
		case r.Status != workflow.Active:
			state = "未完成"
		case !s.Next.IsZero():
			state = "下次 " + s.Next.In(china).Format(time.DateTime)
		}
		fmt.Fprintf(&out, "\n%s · %s · %d 次 · %d ms %s", names[s.Name], state, s.Attempts, s.DurationMS, s.Code)
	}
	if r.Trace != nil && observe.Valid(r.Trace.ID) {
		fmt.Fprintf(&out, "\n/trace %s", r.Trace.ID)
	}
	if r.Status == workflow.Failed {
		fmt.Fprintf(&out, "\n/task retry %s", r.ID)
	}
	return out.String()
}

// taskRoutes registers /task workflow messages ahead of every other command;
// they run before the episode/shortcut line rewrite.
func taskRoutes() []routeHandler {
	return []routeHandler{func(r *routeRequest) (bool, error) {
		if strings.Fields(r.line)[0] != "/task" {
			return false, nil
		}
		return true, r.b.workflowMessage(r.ctx, r.id, r.key, r.line, r.in.Token, r.now)
	}}
}
