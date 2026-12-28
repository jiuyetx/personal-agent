package wechat

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"personal-agent/internal/tools"
)

// Resolve only the bound user's incoming text here. Model replies, notes and
// workers never pass through this router or the approval control plane.
func actionLine(line string, at time.Time) (string, bool) {
	f := strings.Fields(line)
	if len(f) == 0 {
		return "", false
	}
	switch f[0] {
	case "/tools", "/tool", "/reminders", "/remind", "/daily", "/cancel", "/schedule":
		return line, true
	case "/digest":
		return line, len(f) > 1 && f[1] == "on"
	}
	if _, planning := planRequest(line); planning {
		return "", false
	}
	return reminderTool(line, at)
}

func (b *bot) toolScope() tools.Scope {
	if b.Account.Owner == "" || b.Account.Bot == "" {
		return tools.Scope{}
	}
	return tools.Scope{Owner: fmt.Sprintf("wechat-%x", sha256.Sum256([]byte(b.Account.Bot+"\x00"+b.Account.Owner))), Project: b.Project}
}

// Process the receipt, state transition, audit and reply as one commit. Retry
// callbacks always reconstruct the catalog over the latest locked snapshot.
func (b *bot) applyTool(ctx context.Context, id, key, line, token string, now time.Time) error {
	apply := func(d *bot) {
		d.inboundTrace = ctx
		for _, seen := range d.Seen {
			if id == seen {
				return
			}
		}
		d.markSeen(id, token)
		reply := tools.Reply{Text: "项目已变更，请在当前项目重新发起。"}
		if b.Project == d.Project {
			reply = d.runTool(line, now)
		}
		guard := &reviewCitationGuard{Project: d.Project}
		if reply.Status == "pending" {
			guard.ToolTicket = reply.ID
		}
		if reply.Status == "read" {
			guard.ReadTool = reply.Tool
		}
		d.queueGuarded(toolReply(reply), token, guard)
	}
	if b.db != nil {
		raw, err := b.db.ApplyWechatTool(ctx, b.app.Session.ID, key, func(previous []byte) ([]byte, error) {
			d := bot{app: b.app, state: state{Account: b.Account}}
			if err := d.restoreDatabaseState(previous); err != nil {
				return nil, err
			}
			apply(&d)
			return d.state.databaseJSON()
		})
		if err != nil {
			return err
		}
		return b.restoreDatabaseState(raw)
	}
	// File mode also discards uncommitted mutations if persistence fails.
	raw, err := b.state.databaseJSON()
	if err != nil {
		return err
	}
	d := bot{app: b.app, file: b.file, state: state{Account: b.Account}}
	if err = d.restoreDatabaseState(raw); err != nil {
		return err
	}
	apply(&d)
	if err = d.save(); err != nil {
		return err
	}
	b.state = d.state
	return nil
}

func (b *bot) toolCommand(line string, now time.Time) string {
	return toolReply(b.runTool(line, now))
}

func (b *bot) toolSession(now time.Time) (*tools.Session, error) {
	catalog, err := b.actionCatalog()
	if err != nil {
		return nil, err
	}
	return catalog.BindContext(b.inboundTrace, &b.Actions, b.toolScope(), now)
}

func (b *bot) runTool(line string, now time.Time) tools.Reply {
	s, err := b.toolSession(now)
	if err != nil {
		return tools.Reply{Text: "工具会话不可用，未执行。"}
	}
	f := strings.Fields(line)
	if len(f) == 0 {
		return tools.Reply{Text: "未识别的工具。"}
	}
	switch f[0] {
	case "/tools":
		return tools.Reply{Text: b.toolSettings(s, b.toolScope(), f)}
	case "/tool":
		if len(f) < 2 {
			return tools.Reply{Text: "用法 /tool 工具名 {参数}，查看 /tools。"}
		}
		switch tools.Decision(f[1]) {
		case tools.Inspect, tools.Approve, tools.Reject:
			if len(f) != 3 {
				return tools.Reply{Text: "请仅提供审批编号，不能修改待审批参数。"}
			}
			return s.Decide(f[2], tools.Decision(f[1]))
		}
		rest := strings.TrimSpace(strings.TrimPrefix(line, "/tool"))
		raw := strings.TrimSpace(strings.TrimPrefix(rest, f[1]))
		if raw == "" {
			raw = "{}"
		}
		return s.Propose(f[1], []byte(raw))
	}
	// Legacy commands have a closed grammar and cannot declare their risk.
	var name string
	args := tools.Arguments{}
	switch f[0] {
	case "/reminders":
		if len(f) != 1 {
			return tools.Reply{Text: "用法 /reminders"}
		}
		name = listReminders
	case "/cancel":
		if len(f) != 2 {
			return tools.Reply{Text: "用法 /cancel 编号"}
		}
		name = cancelReminder
		args["id"] = f[1]
	case "/remind", "/daily":
		if len(f) < 3 {
			return tools.Reply{Text: "用法 /remind 10m 休息 或 /daily 08:30 读书"}
		}
		name = createReminder
		key := "after"
		if f[0] == "/daily" {
			key = "daily"
		}
		rest := strings.TrimSpace(strings.TrimPrefix(line, f[0]))
		args[key], args["text"] = f[1], strings.TrimSpace(strings.TrimPrefix(rest, f[1]))
	case "/schedule":
		return b.runScheduleCommand(s, line)
	case "/digest":
		if len(f) != 4 || f[1] != "on" {
			return tools.Reply{Text: "用法 /digest on 08:30 21:00"}
		}
		name = setDigest
		args["morning"], args["evening"] = f[2], f[3]
	default:
		return tools.Reply{Text: "未识别的工具。"}
	}
	raw, _ := json.Marshal(args)
	return s.Explicit(name, raw)
}

// Called on each outbox attempt. Withhold stale previews and disabled reads.
func (b *bot) toolDeliveryValid(g *reviewCitationGuard, now time.Time) bool {
	if g.ReadTool == "" && g.ToolTicket == "" {
		return true
	}
	s, err := b.toolSession(now)
	if err != nil || (g.ReadTool != "" && !s.CanRead(g.ReadTool)) {
		return false
	}
	return g.ToolTicket == "" || s.Decide(g.ToolTicket, tools.Inspect).Status == "pending"
}

func toolReply(r tools.Reply) string {
	if r.Status != "pending" {
		return r.Text
	}
	return fmt.Sprintf("待确认，尚未执行\n%s\n有效至 %s 北京时间\n确认 /tool approve %s\n拒绝 /tool reject %s", r.Text, r.Expires.In(china).Format(time.DateTime), r.ID, r.ID)
}

func (b *bot) toolSettings(s *tools.Session, scope tools.Scope, f []string) string {
	var out strings.Builder
	switch {
	case len(f) == 1:
		fmt.Fprintln(&out, "个人工具 · /tool 工具名 {参数}，写入须确认")
		for _, d := range s.List() {
			mode := "原指令直接执行"
			if d.Risk == tools.Query {
				mode = "只读"
			}
			if d.Risk == tools.Confirm || d.Mode == tools.Ask {
				mode = "每次确认"
			}
			if d.Mode == tools.Off {
				mode = "已停用"
			}
			fmt.Fprintf(&out, "%s · %s\n%s\n", d.Name, mode, d.Hint)
		}
		fmt.Fprint(&out, "/tools pending 待审批，/tools audit 操作记录\n/tools off 工具名 停用，ask 原指令也需确认，on 恢复默认。")
	case len(f) == 2 && f[1] == "pending":
		for _, t := range b.Actions.Pending {
			if t.Scope == scope {
				fmt.Fprintf(&out, "%s · %s 到期 · /tool info %s\n", t.Name, t.Expires().In(china).Format("15:04:05"), t.ID)
			}
		}
		if out.Len() == 0 {
			return "当前项目没有待审批操作。"
		}
	case len(f) == 2 && f[1] == "audit":
		list := b.Actions.Audit
		for i := len(list) - 1; i >= max(0, len(list)-10); i-- {
			e := list[i]
			fmt.Fprintf(&out, "%s %s %s %s\n", e.At.In(china).Format("01-02 15:04"), e.Tool, e.Status, e.Ticket)
		}
		if out.Len() == 0 {
			return "还没有工具操作记录。"
		}
	case len(f) == 3:
		if !s.Configure(f[2], tools.Mode(f[1])) {
			return "未注册的工具或不支持的权限设置，请查看 /tools。"
		}
		if tools.Mode(f[1]) == tools.Off {
			for i := range b.Pending {
				d := &b.Pending[i]
				if d.Review != nil && d.Review.ReadTool == f[2] {
					d.Text, d.Review = "工具已停用，已取消发送查询结果。", nil
				}
			}
		}
		return "当前账号的 " + f[2] + " 已设置为 " + f[1] + "。权限变化会使该工具的旧审批失效。"
	default:
		return "用法 /tools、/tools pending、/tools audit、/tools off|ask|on 工具名。"
	}
	return strings.TrimSpace(out.String())
}

// actionRoutes registers tool/reminder commands resolved from the raw
// inbound text, before the episode/shortcut line rewrite.
func actionRoutes() []routeHandler {
	return []routeHandler{func(r *routeRequest) (bool, error) {
		action, ok := actionLine(r.line, r.now)
		if !ok {
			return false, nil
		}
		return true, r.b.applyTool(r.ctx, r.id, r.key, action, r.in.Token, r.now)
	}}
}
