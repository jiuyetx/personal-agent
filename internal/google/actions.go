package google

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	cal "google.golang.org/api/calendar/v3"
	mail "google.golang.org/api/gmail/v1"
)

type ticket struct {
	WorkflowID                           string `json:",omitempty"`
	Kind, Project                        string
	Expires                              time.Time
	Event, ETag, Title                   string
	Start, End                           time.Time
	BeforeStart, BeforeEnd               time.Time
	AllowRestore                         bool
	To, Subject, Body, Thread, InReplyTo string
}

func (a ticket) preview() string {
	switch a.Kind {
	case "send":
		return fmt.Sprintf("发件至 %s\n主题 %s\n正文\n%s", a.To, a.Subject, a.Body)
	case "init":
		return "新建独立的 Personal Agent 日历。"
	}
	extra := ""
	if a.AllowRestore {
		extra = "\n若回读不符且刚写入的版本未被更改，将撤销本次新增或改期。"
	}
	return fmt.Sprintf("%s · 专属日历 · %s\n北京时间 %s 至 %s\n事件 %s", map[string]string{"create": "新增", "move": "改期", "delete": "删除"}[a.Kind], a.Title, a.Start.In(zone).Format("2006-01-02 15:04"), a.End.In(zone).Format("2006-01-02 15:04"), a.Event) + extra
}
func (r *run) check(a ticket) error {
	if a.Kind == "send" {
		if !r.has(mail.GmailSendScope) || !r.has(mail.GmailReadonlyScope) {
			return denied
		}
		return nil
	}
	if !r.has(cal.CalendarAppCreatedScope) {
		return denied
	}
	if a.Kind == "init" {
		if r.Calendar != "" {
			return changed
		}
		for _, v := range r.Results {
			if v.Verify != nil && v.Verify.Ticket.Kind == "init" {
				return errors.New("已有专属日历创建请求待核实，请先检查 Google 日历。")
			}
		}
		return nil
	}
	if r.Calendar == "" {
		return errors.New("请先用 /calendar init 创建专属日历。")
	}
	if a.Kind == "create" || a.Kind == "move" {
		if !a.Start.After(time.Now()) || !a.Start.Before(a.End) || a.End.Sub(a.Start) > 24*time.Hour {
			return invalid
		}
		if err := r.conflicts(a); err != nil {
			return err
		}
	}
	if a.Kind == "move" || a.Kind == "delete" {
		ev, err := r.owned(a.Event)
		if err != nil || ev.Etag != a.ETag {
			return changed
		}
	}
	return nil
}
func (r *run) propose(a ticket) (string, error) {
	if !r.writeAllowed(a.Kind, false) {
		return "", denied
	}
	a.AllowRestore = a.Kind == "create" || a.Kind == "move"
	if err := r.check(a); err != nil {
		return "", err
	}
	return r.saveTicket(a, "")
}

func (r *run) saveTicket(a ticket, draftID string) (string, error) {
	if len(r.Pending) >= 20 {
		return "", errors.New("已有 20 个待审批操作，请先处理或等待过期。")
	}
	a.Project = r.project
	a.WorkflowID = draftID
	a.Expires = time.Now().Add(15 * time.Minute)
	id := rand.Text()[:16]
	r.Pending[id] = a
	if draftID != "" {
		draft := r.Drafts[draftID]
		draft.Phase, draft.Ticket = pending, id
		r.Drafts[draftID] = draft
		if err := r.transition(draftID, "commit", "ok", pending, time.Now()); err != nil {
			return "", err
		}
	} else if err := r.transition(id, "approval", "started", pending, time.Now()); err != nil {
		return "", err
	}
	return r.display(id, a), nil
}
func (r *run) display(id string, a ticket) string {
	approve := "approve"
	if a.Kind == "send" {
		approve = "send"
	}
	return fmt.Sprintf("%s\n确认前不会执行。%s 到期\n/google %s %s\n/google reject %s", a.preview(), a.Expires.In(zone).Format("15:04:05"), approve, id, id)
}
func newEventID() string { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }

func (r *run) decide(op, id string) (string, error) {
	if v, ok := r.Results[id]; ok && v.Project == r.project {
		if op == "resolve" {
			return r.closeUncertain(id, v)
		}
		if op == "info" && v.Verify != nil {
			return r.resumeWrite(id, v)
		}
		return v.result()
	}
	a, ok := r.Pending[id]
	if !ok || a.Project != r.project || !time.Now().Before(a.Expires) {
		return "", changed
	}
	if op == "info" {
		return r.display(id, a), nil
	}
	if op == "reject" {
		delete(r.Pending, id)
		return "已拒绝。", r.save()
	}
	if (op == "send") != (a.Kind == "send") || (op != "send" && op != "approve") {
		return "", invalid
	}
	if !r.writeAllowed(a.Kind, true) {
		return "", denied
	}
	unresolved := 0
	for _, result := range r.Results {
		if result.Verify != nil {
			unresolved++
		}
	}
	if unresolved >= 12 {
		return "", errors.New("已有 12 项写入待核实。请使用原编号查询 /google info。")
	}
	if e := r.clients(); e != nil {
		return "", e
	}
	if e := r.check(a); e != nil {
		return "", e
	}
	if !time.Now().Before(a.Expires) {
		return "", changed
	}
	return r.executeWrite(id, a)
}

var errUncertain = errors.New("结果待核实")
var errCompensated = errors.New("操作失败，已补偿")

func (v receipt) result() (string, error) {
	if v.Verify != nil {
		return v.Text, errUncertain
	}
	if v.Phase == compensated {
		return v.Text, errCompensated
	}
	return v.Text, nil
}

// Closing an uncertain receipt acknowledges manual review and never dispatches
// a provider operation. Keep the original ID consumed.
func (r *run) closeUncertain(id string, v receipt) (string, error) {
	if v.Verify == nil || v.Phase == verified {
		return "", changed
	}
	now := time.Now()
	if v.Phase != needsReview && now.Before(v.Verify.RecoverAfter) {
		return "", errors.New("操作仍在处理，请稍后再核对。")
	}
	v.At, v.Verify = now, nil
	v.Text = "待核实操作已由你关闭，原审批编号已消费。"
	if err := r.advance(id, v, "approval", "uncertain", closed, now); err != nil {
		return "", err
	}
	return v.Text, nil
}
