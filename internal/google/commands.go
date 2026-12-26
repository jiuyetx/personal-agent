package google

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	gmail "google.golang.org/api/gmail/v1"

	"personal-agent/internal/observe"
)

const commandTimeout = 75 * time.Second

const Help = `/google connect calendar | read | write | send
/google status · /google trace · /google health · /google disconnect
/calendar list [今天|明天|日期]
/calendar free 明天 14:00 60
/calendar init
/calendar create 明天 19:00 60 复习
/calendar move 事件编号 明天 20:00 60
/calendar delete 事件编号
/gmail search newer_than:7d
/gmail get 邮件编号 · /gmail summary 邮件编号
/gmail draft 邮件编号 回复要求
/gmail reply 邮件编号 完整正文
/gmail interview 邮件编号 明天 15:00 60 [prep 45]
/google sync on|off · /google brief
/google info|approve|reject 编号
/google trace 编号 · /google info 编号（核验或继续已获批的补偿）
/google resolve 编号（已手动核对，关闭待核实操作）
/google send 编号（仅用于发信）
时间使用北京时间，时长为分钟。`

func Command(line string) (string, bool) {
	f := strings.Fields(line)
	if len(f) == 0 {
		return "", false
	}
	switch strings.ToLower(f[0]) {
	case "/google", "/calendar", "/gmail":
		f[0] = strings.ToLower(f[0])
		return strings.Join(f, " "), true
	}
	switch strings.TrimRight(line, "？?。") {
	case "今天有什么安排", "今天的日程", "今天有什么日程":
		return "/calendar list 今天", true
	case "明天有什么安排", "明天的日程", "明天有什么日程":
		return "/calendar list 明天", true
	case "今天有哪些重要邮件":
		return "/gmail search in:inbox is:important newer_than:1d", true
	case "最近有没有面试邀请":
		return "/gmail search newer_than:30d {面试 interview}", true
	}
	return "", false
}

type Response struct {
	RetryAt            time.Time
	Text, Epoch, Trace string
	Failed             bool
	Prep               int
}

func (s *Service) CurrentEpoch(ctx context.Context) (string, error) {
	r, e := s.load(ctx, "")
	if e != nil {
		return "", e
	}
	return r.Epoch, nil
}
func (s *Service) Execute(ctx context.Context, project, line string, expected *string) Response {
	return s.ExecuteQueued(ctx, project, line, expected, "")
}

// ExecuteQueued receives a stable delivery ID from the authenticated host.
func (s *Service) ExecuteQueued(ctx context.Context, project, line string, expected *string, deliveryID string) Response {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	r, e := s.load(ctx, project)
	if e != nil {
		return Response{Text: unavailable.Error(), Failed: true}
	}
	if expected != nil && *expected != r.Epoch {
		return Response{Text: changed.Error(), Failed: true, Epoch: r.Epoch}
	}
	f := strings.Fields(line)
	if len(f) == 0 || len(line) > 8192 {
		return Response{Text: invalid.Error(), Failed: true, Epoch: r.Epoch}
	}
	stage := "command"
	switch f[0] {
	case "/calendar":
		stage = "calendar"
	case "/gmail":
		stage = "gmail"
	case "poll":
		stage = "sync"
	case "/google":
		stage = "google"
	default:
		return Response{Text: invalid.Error(), Failed: true, Epoch: r.Epoch}
	}
	if len(f) > 1 {
		switch f[1] {
		case "trace", "health", "list", "free", "create", "move", "delete", "init", "search", "summary", "get", "draft", "reply", "interview", "connect", "status", "approve", "reject", "resolve", "info", "sync", "disconnect", "brief", "send":
			stage += "." + f[1]
		}
	}
	if line == "poll" && !r.Sync.Enabled {
		return Response{Epoch: r.Epoch}
	}
	if !observe.Active(ctx) && observe.Enabled(ctx) {
		ctx = observe.Start(ctx, "google", "", time.Now())
		defer func() { observe.End(ctx, e) }()
	}
	if id := observe.TraceID(ctx); id != "" {
		r.id = id
		r.ctx = ctx
	}
	r.jobID = deliveryID
	var text string
	e = r.trace(stage, func() error { var err error; text, err = r.command(f); return err })
	if e != nil {
		if errors.Is(e, ErrStaleRevision) {
			text = changed.Error()
		} else if (e != errUncertain && e != errCompensated) || text == "" {
			text = e.Error()
		}
		if line == "poll" {
			text = ""
		}
	}
	return Response{Text: text, Epoch: r.Epoch, Trace: r.id, Failed: e != nil, Prep: r.prep, RetryAt: r.retryAt}
}
func (r *run) command(f []string) (string, error) {
	if !r.commandAllowed(f) {
		return "", denied
	}
	switch f[0] {
	case "/calendar", "/gmail", "poll":
		if e := r.clients(); e != nil {
			return "", e
		}
		if f[0] == "/calendar" {
			return r.calendar(f[1:])
		}
		if f[0] == "poll" {
			return r.poll()
		}
		return r.mailCommand(f[1:])
	}
	if len(f) == 1 {
		return Help, nil
	}
	switch f[1] {
	case "help":
		return Help, nil
	case "trace":
		if len(f) == 3 {
			return r.workflowTrace(f[2])
		}
		if len(f) != 2 {
			return "", invalid
		}
		if reader, ok := r.db.(interface {
			GoogleTrace(context.Context, string) (string, error)
		}); ok {
			text, e := reader.GoogleTrace(r.ctx, r.owner)
			if e == nil {
				return text, nil
			}
		}
		return "", unavailable
	case "health":
		return r.workflowHealth()
	case "status":
		return r.status(), nil
	case "connect":
		return r.connect(strings.Join(f[2:], " "))
	case "disconnect":
		if len(f) == 2 {
			return r.disconnect()
		}
	case "approve", "reject", "resolve", "info", "send":
		if len(f) == 3 {
			return r.decide(f[1], f[2])
		}
	case "sync":
		if len(f) != 3 {
			return "", invalid
		}
		if f[2] == "off" {
			r.Sync = checkpoint{}
			return "已停止 Gmail 通知。", r.save()
		}
		if f[2] == "on" {
			if !r.has(gmail.GmailReadonlyScope) {
				return "", denied
			}
			if r.Sync.Enabled {
				return "Gmail 通知已开启。", nil
			}
			if e := r.clients(); e != nil {
				return "", e
			}
			return "已开启新邮件提醒，微信服务每五分钟检查一次。", r.baseline()
		}
	case "brief":
		if err := r.clients(); err != nil {
			return "", err
		}
		d, _ := r.day("")
		events, e := r.agenda(d)
		if e != nil {
			return "", e
		}
		if !r.has(gmail.GmailReadonlyScope) {
			return events, nil
		}
		list, e := r.search("in:inbox is:unread")
		if e != nil {
			return "", errors.New("邮件读取失败，请单独使用 /calendar list。")
		}
		return events + "\n" + list, nil
	}
	return "", invalid
}

func (r *run) workflowTrace(id string) (string, error) {
	var workflowID string
	if t, ok := r.Pending[id]; ok && t.Project == r.project {
		workflowID = t.WorkflowID
	} else if v, ok := r.Results[id]; ok && v.Project == r.project {
		workflowID = v.WorkflowID
	} else if d, ok := r.Drafts[id]; ok && d.Project == r.project {
		workflowID = id
	} else {
		return "", changed
	}
	if workflowID == "" {
		workflowID = id
	}
	reader, ok := r.db.(interface {
		GoogleWorkflowTrace(context.Context, string, string) (string, error)
	})
	if !ok {
		return "", unavailable
	}
	text, err := reader.GoogleWorkflowTrace(r.ctx, r.owner, workflowID)
	if err != nil {
		return "", unavailable
	}
	return text, nil
}

func (r *run) workflowHealth() (string, error) {
	reader, ok := r.db.(healthStore)
	if !ok {
		return "", unavailable
	}
	stats, err := reader.GoogleWorkflowHealth(r.ctx, r.owner)
	if err != nil {
		return "", unavailable
	}
	var out strings.Builder
	fmt.Fprintln(&out, "Google 工作流 · 最近 24 小时")
	for _, h := range stats {
		fmt.Fprintf(&out, "%s · %d 次 · 异常 %d 次（%.0f%%）· P95 %d ms", h.Stage, h.Count, h.Errors, 100*float64(h.Errors)/float64(h.Count), h.P95MS)
		if h.FailureAlert() {
			out.WriteString(" · 失败率告警")
		}
		if h.LatencyAlert() {
			out.WriteString(" · 延迟告警")
		}
		out.WriteByte('\n')
	}
	waiting := 0
	for _, v := range r.Results {
		if v.Project == r.project && v.Verify != nil {
			waiting++
		}
	}
	fmt.Fprintf(&out, "当前项目待核实写入 %d 项", waiting)
	return out.String(), nil
}
