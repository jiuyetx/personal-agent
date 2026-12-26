package google

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/mail"
	"slices"
	"strings"
	"time"

	cal "google.golang.org/api/calendar/v3"
	gmail "google.golang.org/api/gmail/v1"
	"google.golang.org/api/googleapi"

	"personal-agent/internal/observe"
)

type verification struct {
	ConfirmedText       string `json:",omitempty"`
	Ticket              writeIntent
	Calendar, Ref, ETag string
	RecoverAfter        time.Time
	Restoring           bool `json:",omitempty"` // A legacy inverse has already been dispatched.
}

// Keep only the approved fields needed for readback and conditional rollback.
type writeIntent struct {
	Kind, Event, ETag, Title, To string
	Start, End                   time.Time
	BeforeStart, BeforeEnd       time.Time
	AllowRestore                 bool
}

func (v *verification) UnmarshalJSON(raw []byte) error {
	type current verification
	saved := struct {
		*current
		Kind, Event, Title, SentID, To string
		Start, End                     time.Time
	}{current: (*current)(v)}
	if err := json.Unmarshal(raw, &saved); err != nil {
		return err
	}
	if saved.Kind != "" && v.Ticket.Kind == "" {
		v.Ticket = writeIntent{Kind: saved.Kind, Event: saved.Event, Title: saved.Title, To: saved.To, Start: saved.Start, End: saved.End}
		v.Ref = saved.SentID
		if saved.Kind == "init" {
			v.Ref, v.Calendar = v.Calendar, ""
		}
	}
	return nil
}

func (r *run) executeWrite(id string, a ticket) (string, error) {
	start := time.Now()
	unknown := "执行结果待核实。请使用 /google info " + id + " 核验，避免重复提交。"
	if a.Kind == "send" {
		unknown += " 也可在已发送中搜索 rfc822msgid:" + id + "@personal-agent.invalid"
	}
	if a.Event != "" {
		unknown += " 事件 " + a.Event
	}
	// The approval and the write intent are committed together. Restart never
	// dispatches a second forward write, even if the first reply was lost.
	intent := writeIntent{
		Kind: a.Kind, Event: a.Event, ETag: a.ETag, Title: a.Title, To: a.To, Start: a.Start, End: a.End,
		BeforeStart: a.BeforeStart, BeforeEnd: a.BeforeEnd, AllowRestore: a.AllowRestore,
	}
	check := verification{Ticket: intent, Calendar: r.Calendar, RecoverAfter: start.Add(commandTimeout)}
	v := receipt{WorkflowID: a.WorkflowID, Project: r.project, Text: unknown, At: start, Verify: &check}
	if err := r.advance(id, v, "approval", "ok", callingAPI, start); err != nil {
		return "", err
	}
	start = time.Now()
	var ref, etag string
	err := r.trace("execute."+a.Kind, func() error {
		var err error
		if a.Kind == "send" {
			ref, err = r.dispatchMail(id, a)
		} else {
			ref, etag, err = r.dispatchCalendar(a)
		}
		return err
	})
	check.Ref, check.ETag = ref, etag
	// Audit or transport failure may accompany a reference. A delete
	// already knows its target ID, which alone says nothing about success.
	if err != nil {
		_ = r.advance(id, v, "api", "uncertain", needsReview, start)
		return unknown, errUncertain
	}
	if err := r.advance(id, v, "api", "ok", verifying, start); err != nil {
		return unknown, errUncertain
	}
	v.Phase = verifying
	return r.finishVerification(id, v)
}

func (r *run) resumeWrite(id string, v receipt) (_ string, err error) {
	check := *v.Verify
	// Another process may still be making the original write. CAS claims
	// reconciliation and compensation so peers never act on a stale receipt.
	start := time.Now()
	if (v.Phase == callingAPI || v.Phase == verifying || v.Phase == compensating) && start.Before(check.RecoverAfter) {
		return v.result()
	}
	defer func() { observe.Step(r.ctx, "google.reconcile", start, err, 0) }()
	if !r.writeAllowed(check.Ticket.Kind, true) ||
		(check.Ticket.Kind == "send" && !r.has(gmail.GmailReadonlyScope)) ||
		(check.Ticket.Kind != "send" && (r.Calendar != check.Calendar || !r.has(cal.CalendarAppCreatedScope))) {
		return "", denied
	}
	if v.Phase == verified {
		return r.commitVerified(id, v)
	}
	if err := r.clients(); err != nil {
		return "", err
	}
	check.RecoverAfter = start.Add(commandTimeout)
	v.Verify = &check
	if v.Phase == compensating {
		if err := r.advance(id, v, "compensate", "started", compensating, start); err != nil {
			return v.Text, errUncertain
		}
		return r.finishCompensation(id, v)
	}
	if err := r.advance(id, v, "verify", "started", verifying, start); err != nil {
		return v.Text, errUncertain
	}
	return r.finishVerification(id, v)
}

func (r *run) finishVerification(id string, v receipt) (string, error) {
	check := v.Verify
	start := time.Now()
	var text string
	var mismatch bool
	err := r.trace("verify."+check.Ticket.Kind, func() error {
		var err error
		text, mismatch, err = r.verifyWrite(id, *check)
		return err
	})
	if mismatch && check.Ticket.AllowRestore && check.ETag != "" {
		if err := r.advance(id, v, "verify", "conflict", compensating, start); err != nil {
			return v.Text, errUncertain
		}
		return r.finishCompensation(id, v)
	}
	if err != nil || text == "" {
		_ = r.advance(id, v, "verify", "uncertain", needsReview, start)
		return v.Text, errUncertain
	}
	confirmed := *check
	confirmed.ConfirmedText = text
	v.Verify = &confirmed
	if err := r.advance(id, v, "verify", "ok", verified, start); err != nil {
		return v.Text, errUncertain
	}
	return r.commitVerified(id, v)
}

func (r *run) commitVerified(id string, v receipt) (string, error) {
	start := time.Now()
	check := v.Verify
	if check == nil || check.ConfirmedText == "" {
		return v.Text, errUncertain
	}
	// Phase and local reference are committed in one CAS with the event.
	previousCalendar := r.Calendar
	if check.Ticket.Kind == "init" {
		r.Calendar = check.Ref
	}
	v.At, v.Text, v.Verify = start, check.ConfirmedText, nil
	final := completed
	if check.Restoring {
		final = compensated
		v.Text = "日程写入与审批不符，已撤销本次变更并回读核验。"
	}
	if err := r.advance(id, v, "commit", "ok", final, start); err != nil {
		r.Calendar = previousCalendar
		return "外部操作已核验，本地记录待核实。请使用 /google info " + id + "。", errUncertain
	}
	v.Phase = final
	return v.result()
}

func (r *run) verifyWrite(id string, v verification) (string, bool, error) {
	a := v.Ticket
	switch a.Kind {
	case "send":
		text, err := r.verifyMail(id, v.Ref, a.To)
		return text, false, err
	case "init":
		if !r.validCalendar(v.Ref) {
			return "", false, unavailable
		}
		c, err := r.cal.Calendars.Get(v.Ref).Context(r.ctx).Do()
		if err != nil || c.Id != v.Ref || c.Summary != "Personal Agent" || c.TimeZone != "Asia/Shanghai" {
			return "", false, unavailable
		}
		return "已创建并绑定 Personal Agent 专属日历。", false, nil
	case "delete":
		if r.eventAbsent(a.Event) {
			return "日程已删除并核验。", false, nil
		}
	case "create", "move":
		ev, err := r.owned(a.Event)
		if err != nil {
			return "", false, err
		}
		start, startErr := time.Parse(time.RFC3339, ev.Start.DateTime)
		end, endErr := time.Parse(time.RFC3339, ev.End.DateTime)
		if startErr != nil || endErr != nil {
			return "", false, unavailable
		}
		if a.Start.Equal(start) && a.End.Equal(end) && ev.Summary == a.Title {
			return "日程已保存并回读核验。编号 " + a.Event + "。", false, nil
		}
		// A changed version may include edits from outside the workflow.
		return "", v.ETag != "" && v.ETag != a.ETag && ev.Etag == v.ETag, changed
	}
	return "", false, unavailable
}

func (r *run) verifyMail(id, ref, to string) (string, error) {
	key := id + "@personal-agent.invalid"
	recovered := ref == ""
	if recovered {
		search, err := r.gmail.Users.Messages.List("me").Q("in:sent rfc822msgid:" + key).MaxResults(2).Context(r.ctx).Do()
		if err != nil || search.NextPageToken != "" || len(search.Messages) != 1 || search.Messages[0] == nil {
			return "", unavailable
		}
		ref = search.Messages[0].Id
	}
	if !messageID.MatchString(ref) {
		return "", unavailable
	}
	get := r.gmail.Users.Messages.Get("me", ref).Format("minimal")
	if recovered {
		get.Format("metadata").MetadataHeaders("To", "Message-ID")
	}
	got, err := get.Context(r.ctx).Do()
	if err != nil || got.Id != ref || !slices.Contains(got.LabelIds, "SENT") {
		return "", unavailable
	}
	if recovered {
		addr, err := mail.ParseAddress(header(got, "To"))
		if err != nil || !strings.EqualFold(addr.Address, to) || header(got, "Message-ID") != "<"+key+">" {
			return "", changed
		}
	}
	return "已在 Gmail 已发送中核验。编号 " + ref, nil
}

func (r *run) eventAbsent(id string) bool {
	ev, err := r.cal.Events.Get(r.Calendar, id).Context(r.ctx).Do()
	var api *googleapi.Error
	return err == nil && ev.Id == id && ev.Status == "cancelled" ||
		errors.As(err, &api) && (api.Code == 404 || api.Code == 410)
}

func (r *run) finishCompensation(id string, v receipt) (string, error) {
	start := time.Now()
	err := r.trace("compensate."+v.Verify.Ticket.Kind, func() error {
		return r.compensate(*v.Verify)
	})
	if err != nil {
		check := *v.Verify
		check.RecoverAfter = time.Now()
		v.Verify = &check
		v.Text = "补偿结果待核实。请使用 /google info " + id + "，若事件版本已变更，请在 Google 日历手动核对。"
		_ = r.advance(id, v, "compensate", "conflict", compensating, start)
		slog.Warn("Google workflow compensation requires review", "stage", "compensate")
		return v.result()
	}
	v.At, v.Text, v.Verify = time.Now(), "回读与审批内容不符，已撤销本次日程变更并核验。", nil
	if err := r.advance(id, v, "compensate", "ok", compensated, start); err != nil {
		return "撤销结果待本地核实。请使用 /google info " + id + "。", errUncertain
	}
	return v.Text, errCompensated
}

func (r *run) compensate(v verification) error {
	a := v.Ticket
	if r.Calendar == "" || r.Calendar != v.Calendar || v.ETag == "" || !a.AllowRestore {
		return denied
	}
	if a.Kind == "create" && r.eventAbsent(a.Event) {
		return nil
	}
	ev, err := r.owned(a.Event)
	if err != nil {
		return err
	}
	if a.Kind == "move" && hasSavedSlot(ev, a) {
		return nil
	}
	if ev.Etag != v.ETag {
		return changed
	}
	switch a.Kind {
	case "create":
		if !r.writeAllowed("delete", true) {
			return denied
		}
		call := r.cal.Events.Delete(r.Calendar, a.Event).Context(r.ctx)
		call.Header().Set("If-Match", v.ETag)
		if call.Do() == nil && r.eventAbsent(a.Event) {
			return nil
		}
	case "move":
		if !r.writeAllowed("move", true) || !a.BeforeStart.Before(a.BeforeEnd) || r.conflicts(ticket{Event: a.Event, Start: a.BeforeStart, End: a.BeforeEnd}) != nil {
			return changed
		}
		body := &cal.Event{Start: &cal.EventDateTime{DateTime: stamp(a.BeforeStart)}, End: &cal.EventDateTime{DateTime: stamp(a.BeforeEnd)}}
		call := r.cal.Events.Patch(r.Calendar, a.Event, body).Context(r.ctx)
		call.Header().Set("If-Match", v.ETag)
		if _, err := call.Do(); err == nil {
			if got, err := r.owned(a.Event); err == nil && hasSavedSlot(got, a) {
				return nil
			}
		}
	}
	return changed
}

func hasSavedSlot(ev *cal.Event, a writeIntent) bool {
	start, _ := time.Parse(time.RFC3339, ev.Start.DateTime)
	end, _ := time.Parse(time.RFC3339, ev.End.DateTime)
	return a.BeforeStart.Equal(start) && a.BeforeEnd.Equal(end) && strings.TrimSpace(ev.Summary) == a.Title
}
