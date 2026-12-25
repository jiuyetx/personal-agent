package google

import (
	"errors"
	"net/mail"
	"slices"
	"strings"
	"time"

	cal "google.golang.org/api/calendar/v3"
	gmail "google.golang.org/api/gmail/v1"
	"google.golang.org/api/googleapi"
)

// Retained only in the encrypted owner record until verified or expired.
// Never persist a sendable message, approval or bearer token here.
type verification struct {
	Kind, Event, Calendar, Title string
	Start, End                   time.Time
	SentID, To                   string
	Restoring                    bool
}

func (v receipt) result() (string, error) {
	if v.Verify != nil {
		return v.Text, errUncertain
	}
	if v.Compensated {
		return v.Text, errCompensated
	}
	return v.Text, nil
}

func (r *run) checkpoint(id string, v receipt) error {
	r.Results[id] = v
	return r.save()
}

func (r *run) executeWrite(id string, a ticket) (string, error) {
	// The revision check atomically consumes the ticket across workers.
	// After this point only a read-only reconciliation may be replayed.
	delete(r.Pending, id)
	probe := &verification{Kind: a.Kind, Event: a.Event, Calendar: r.Calendar, Title: a.Title, Start: a.Start, End: a.End, To: a.To}
	unknown := "执行结果待核实，切勿重复提交。请用 /google info " + id + " 只读核验。"
	if a.Kind == "send" {
		unknown += " 在已发送中搜索 rfc822msgid:" + id + "@personal-agent.invalid"
	} else if a.Event != "" {
		unknown += " 事件 " + a.Event
	}
	v := receipt{Project: r.project, Text: unknown, At: r.now, Verify: probe}
	if err := r.checkpoint(id, v); err != nil {
		return "", err
	}
	var tag string
	err := r.trace("execute."+a.Kind, func() error {
		var err error
		switch a.Kind {
		case "send":
			probe.SentID, err = r.send(id, a)
		case "init":
			probe.Calendar, err = r.writeCalendar(a)
		default:
			tag, err = r.writeCalendar(a)
			return err
		}
		if err != nil {
			return err
		}
		// Save generated provider IDs before the separate verification call.
		return r.checkpoint(id, v)
	})
	if err != nil {
		return v.result()
	}
	text, observed, err := r.verify(id, probe)
	if err == nil {
		return r.complete(id, v, text)
	}
	// Only an owned, demonstrably incorrect *same version* may be undone.
	// Never compensate a timeout, a later edit, a send or an approved delete.
	if !a.AllowRestore || tag == "" || tag == a.ETag || observed != tag || !errors.Is(err, changed) {
		return v.result()
	}
	return r.restore(id, v, a, tag)
}

func (r *run) reconcile(id string, v receipt) (string, error) {
	if err := r.clients(); err != nil {
		return "", err
	}
	var text string
	err := r.trace("reconcile."+v.Verify.Kind, func() error {
		var err error
		text, _, err = r.verify(id, v.Verify)
		return err
	})
	if err != nil {
		return v.result()
	}
	return r.complete(id, v, text)
}

func (r *run) complete(id string, v receipt, text string) (string, error) {
	done := receipt{Project: v.Project, At: v.At, Text: text}
	if v.Verify.Restoring {
		done.Compensated = true
		done.Text = "日程写入与审批不符，已撤销本次变更并回读核验。"
	}
	if v.Verify.Kind == "init" {
		r.Calendar = v.Verify.Calendar
	}
	if err := r.checkpoint(id, done); err != nil {
		return v.result()
	}
	return done.result()
}

func (r *run) verify(id string, p *verification) (text, observed string, err error) {
	err = r.trace("verify."+p.Kind, func() error {
		if p.Kind == "send" {
			var e error
			text, e = r.sentMessage(id, p)
			return e
		}
		if !r.has(cal.CalendarAppCreatedScope) || p.Calendar == "" {
			return denied
		}
		if p.Kind == "init" {
			if r.Calendar != "" && r.Calendar != p.Calendar {
				return changed
			}
			c, e := r.cal.Calendars.Get(p.Calendar).Context(r.ctx).Do()
			if e != nil || c.Id != p.Calendar || c.Summary != "Personal Agent" || c.TimeZone != "Asia/Shanghai" {
				return unavailable
			}
			text = "已创建并回读核验 Personal Agent 专属日历。"
			return nil
		}
		if p.Calendar != r.Calendar || !eventID.MatchString(p.Event) {
			return denied
		}
		if p.Kind == "delete" {
			ev, e := r.cal.Events.Get(r.Calendar, p.Event).Context(r.ctx).Do()
			var api *googleapi.Error
			if (e == nil && ev.Id == p.Event && ev.Status == "cancelled") || (errors.As(e, &api) && (api.Code == 404 || api.Code == 410)) {
				text = "日程已删除并核验。"
				return nil
			}
			return unavailable
		}
		if p.Kind != "create" && p.Kind != "move" {
			return invalid
		}
		ev, e := r.owned(p.Event)
		if e != nil {
			return e
		}
		start, sa := time.Parse(time.RFC3339, ev.Start.DateTime)
		end, ea := time.Parse(time.RFC3339, ev.End.DateTime)
		if sa != nil || ea != nil {
			return unavailable
		}
		observed = ev.Etag
		if !p.Start.Equal(start) || !p.End.Equal(end) || ev.Summary != p.Title {
			return changed
		}
		text = "日程已保存并回读核验。编号 " + p.Event + "。"
		return nil
	})
	return
}

func (r *run) restore(id string, v receipt, a ticket, tag string) (string, error) {
	inverse := ticket{Event: a.Event, ETag: tag, Title: a.Title}
	switch a.Kind {
	case "create":
		inverse.Kind = "delete"
	case "move":
		if a.BeforeStart.IsZero() || !a.BeforeStart.Before(a.BeforeEnd) {
			return v.result()
		}
		inverse.Kind = "move"
		inverse.Start, inverse.End = a.BeforeStart, a.BeforeEnd
	default:
		return v.result()
	}
	if !r.writeAllowed(inverse.Kind, true) {
		return v.result()
	}
	// CAS again before sending the conditional inverse. Concurrent grant
	// revocation, a stale snapshot, or a newer provider ETag blocks it.
	v.Verify = &verification{Kind: inverse.Kind, Event: a.Event, Calendar: r.Calendar, Title: a.Title, Start: inverse.Start, End: inverse.End, Restoring: true}
	v.Text = "日程写入不符，撤销结果待核实。请用 /google info " + id + " 只读核验。"
	if err := r.checkpoint(id, v); err != nil {
		return v.result()
	}
	err := r.trace("compensate."+a.Kind, func() error {
		if _, e := r.writeCalendar(inverse); e != nil {
			return e
		}
		_, _, e := r.verify(id, v.Verify)
		return e
	})
	if err != nil {
		return v.result()
	}
	return r.complete(id, v, "")
}

// Gmail does not offer a reversible send. If its POST response was lost,
// a search hit alone is insufficient: verify SENT, Message-ID and recipient.
func (r *run) sentMessage(id string, p *verification) (string, error) {
	if !r.has(gmail.GmailReadonlyScope) {
		return "", denied
	}
	key := id + "@personal-agent.invalid"
	mid := p.SentID
	if mid == "" {
		list, e := r.gmail.Users.Messages.List("me").Q("in:sent rfc822msgid:" + key).MaxResults(2).Context(r.ctx).Do()
		if e != nil || len(list.Messages) != 1 || list.Messages[0] == nil || list.NextPageToken != "" {
			return "", unavailable
		}
		mid = list.Messages[0].Id
	}
	if !messageID.MatchString(mid) {
		return "", unavailable
	}
	get := r.gmail.Users.Messages.Get("me", mid)
	if p.SentID == "" {
		get.Format("metadata").MetadataHeaders("To", "Message-ID")
	} else {
		get.Format("minimal")
	}
	got, e := get.Context(r.ctx).Do()
	if e != nil || got.Id != mid || !slices.Contains(got.LabelIds, "SENT") {
		return "", unavailable
	}
	if p.SentID == "" {
		addr, e := mail.ParseAddress(header(got, "To"))
		if e != nil || !strings.EqualFold(addr.Address, p.To) || header(got, "Message-ID") != "<"+key+">" {
			return "", changed
		}
	}
	return "已在 Gmail 已发送中核验。编号 " + mid, nil
}
