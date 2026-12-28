package webchat

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	calendar "google.golang.org/api/calendar/v3"
	gmail "google.golang.org/api/gmail/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

// conflictError refuses a calendar approval because the slot overlaps an
// existing event. The action stays pending; the client may approve again
// with force after showing the conflicts.
type conflictError struct{ Conflicts []string }

func (e conflictError) Error() string { return "calendar event conflicts with an existing event" }

// permanentActionErr reports failures that retrying the same approval cannot
// fix: bad payload, revoked grant, denied mode. Everything else (network,
// Google 5xx, timeouts) leaves the action pending for another attempt.
func permanentActionErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errInvalid) || errors.Is(err, errDenied) || errors.Is(err, errMissing) ||
		errors.Is(err, errGoogleLogin) || errors.Is(err, errConflict) {
		return true
	}
	var api *googleapi.Error
	if errors.As(err, &api) {
		return api.Code < 500
	}
	return false
}

func actionKindConnector(kind string) string {
	if kind == "calendar_event" {
		return "calendar"
	}
	return "gmail"
}

// calendarConflicts lists events overlapping [start,end) on the primary
// calendar. The query window reaches back one month so multi-day events are
// seen; results are filtered by real overlap and capped for display.
func calendarConflicts(ctx context.Context, api *calendar.Service, start, end time.Time) ([]string, error) {
	list, err := api.Events.List("primary").
		TimeMin(start.Add(-31 * 24 * time.Hour).Format(time.RFC3339)).
		TimeMax(end.Format(time.RFC3339)).
		SingleEvents(true).OrderBy("startTime").MaxResults(250).
		Fields("items(summary,start,end,status)").Context(ctx).Do()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, ev := range list.Items {
		if ev.Status == "cancelled" || ev.Start == nil || ev.End == nil {
			continue
		}
		es, ee := eventSpan(ev)
		if ee.After(start) == false || !es.Before(end) {
			continue
		}
		title := ev.Summary
		if title == "" {
			title = "未命名日程"
		}
		out = append(out, fmt.Sprintf("%s（%s → %s）", title, es.In(beijing).Format("01-02 15:04"), ee.In(beijing).Format("01-02 15:04")))
		if len(out) >= 8 {
			break
		}
	}
	return out, nil
}

func eventSpan(ev *calendar.Event) (time.Time, time.Time) {
	parse := func(dt *calendar.EventDateTime) (time.Time, bool) {
		if dt == nil {
			return time.Time{}, false
		}
		if dt.Date != "" {
			if d, err := time.Parse("2006-01-02", dt.Date); err == nil {
				return d, true
			}
			return time.Time{}, false
		}
		if t, err := time.Parse(time.RFC3339, dt.DateTime); err == nil {
			return t, true
		}
		return time.Time{}, false
	}
	// All-day end dates are exclusive; shift by a day for overlap math.
	if ev.Start != nil && ev.Start.Date != "" {
		if s, ok := parse(ev.Start); ok {
			e := s.Add(24 * time.Hour)
			if ee, ok2 := parse(ev.End); ok2 {
				e = ee
			}
			return s, e
		}
	}
	s, _ := parse(ev.Start)
	e, _ := parse(ev.End)
	return s, e
}

// executeAction performs an approved proposal against the owner's Google
// grants. Calendar approvals re-check overlaps; a conflict returns
// conflictError and leaves the action pending unless the payload carries
// force from an explicit second approval.
func (s *server) executeAction(ctx context.Context, owner int64, id string, force bool) (actionRow, *actionReceipt, error) {
	st, ok := s.store.(*store)
	if !ok {
		return actionRow{}, nil, errors.New("store unavailable")
	}
	row, p, _, err := st.actionGet(ctx, owner, id)
	if err != nil {
		return row, nil, err
	}
	if row.Status != "pending" {
		return row, nil, errConflict
	}
	if force && !p.Force {
		p.Force = true
		sealed, err := st.actionSeal(owner, id, p)
		if err != nil {
			return row, nil, err
		}
		if err := st.actionSetPayload(ctx, owner, id, sealed); err != nil {
			return row, nil, err
		}
	}
	g := s.googleApps
	if g == nil {
		return row, nil, errors.New("Google connectors are not configured")
	}
	rec, err := s.googleConn(ctx, owner, actionKindConnector(row.Kind), p.Account)
	if err != nil {
		return row, nil, err
	}
	if rec.Account.Mode != "manage" {
		return row, nil, errors.New("this account only has read permission; reconnect with manage access in the app")
	}
	rec, err = g.refresh(ctx, owner, rec)
	if err != nil {
		return row, nil, err
	}
	httpClient := g.authorized(rec.Token)

	var detail string
	switch row.Kind {
	case "gmail_send", "gmail_reply":
		service, e := gmail.NewService(ctx, option.WithHTTPClient(httpClient))
		if e != nil {
			return row, nil, e
		}
		box := mailbox{api: service, rec: rec, owner: owner}
		if rules, e := st.mailRules(ctx, owner); e == nil {
			box.rules = rules
		}
		preview := mailPreview{From: rec.Account.Email, To: p.To, Subject: p.Subject, Body: p.Body,
			thread: p.Thread, ref: p.Reference, owner: owner}
		out, e := sendPrepared(ctx, box, preview)
		if e != nil {
			return s.failAction(ctx, owner, id, row, actionReceipt{OK: false, Error: actionErrorText(e)}, e)
		}
		if m, ok := out.(map[string]string); ok {
			detail = m["id"]
		}
	case "gmail_modify":
		service, e := gmail.NewService(ctx, option.WithHTTPClient(httpClient))
		if e != nil {
			return row, nil, e
		}
		box := mailbox{api: service, rec: rec, owner: owner}
		out, e := box.modify(ctx, p.MessageID, p.MailAction)
		if e != nil {
			return s.failAction(ctx, owner, id, row, actionReceipt{OK: false, Error: actionErrorText(e)}, e)
		}
		detail = out.ID
	case "calendar_event":
		api, e := calendar.NewService(ctx, option.WithHTTPClient(httpClient))
		if e != nil {
			return row, nil, e
		}
		start, e1 := time.Parse(time.RFC3339, p.Start)
		end, e2 := time.Parse(time.RFC3339, p.End)
		if e1 != nil || e2 != nil || !end.After(start) {
			return s.failAction(ctx, owner, id, row, actionReceipt{OK: false, Error: "invalid event time"}, errInvalid)
		}
		conflicts, e := calendarConflicts(ctx, api, start, end)
		if e != nil {
			return row, nil, e
		}
		if len(conflicts) > 0 && !p.Force {
			return row, nil, conflictError{Conflicts: conflicts}
		}
		out, e := calendarOperation(ctx, api, "createEvent", connectorRequest{ID: id, Subject: p.Title, Start: p.Start, End: p.End})
		if e != nil {
			return s.failAction(ctx, owner, id, row, actionReceipt{OK: false, Error: actionErrorText(e)}, e)
		}
		if m, ok := out.(map[string]string); ok {
			detail = m["id"]
		}
	default:
		return s.failAction(ctx, owner, id, row, actionReceipt{OK: false, Error: "unknown action kind"}, errInvalid)
	}
	return s.failAction(ctx, owner, id, row, actionReceipt{OK: true, Detail: detail}, nil)
}

// failAction adapts finishAction to executeAction's three-value return.
func (s *server) failAction(ctx context.Context, owner int64, id string, row actionRow, receipt actionReceipt, cause error) (actionRow, *actionReceipt, error) {
	rcpt, err := s.finishAction(ctx, owner, id, row, receipt, cause)
	return row, rcpt, err
}

// finishAction stores the receipt and terminal status. Permanent failures
// close the action; transient ones keep it pending so approval can retry.
func (s *server) finishAction(ctx context.Context, owner int64, id string, row actionRow, receipt actionReceipt, cause error) (*actionReceipt, error) {
	st := s.store.(*store)
	if cause != nil && !permanentActionErr(cause) {
		return &receipt, cause
	}
	status := "executed"
	if cause != nil {
		status = "failed"
	}
	sealed, err := st.actionSealReceipt(owner, id, receipt)
	if err != nil {
		return &receipt, err
	}
	if err := st.actionDecide(ctx, owner, id, status, sealed); err != nil {
		return &receipt, err
	}
	return &receipt, cause
}

func actionErrorText(err error) string {
	switch {
	case errors.Is(err, errGoogleLogin):
		return "Google 授权已失效，请重新连接账号"
	case errors.Is(err, errDenied):
		return "该账号没有管理权限"
	case errors.Is(err, errInvalid):
		return "请求内容无效"
	case errors.Is(err, errMissing):
		return "目标邮件或账号不存在"
	case errors.Is(err, errConflict):
		return "操作冲突，请刷新后重试"
	}
	var api *googleapi.Error
	if errors.As(err, &api) {
		return fmt.Sprintf("Google 服务返回 %d", api.Code)
	}
	return "执行失败，请稍后重试"
}

// validateActionPayload checks proposal fields before they are sealed. It is
// shared by the agent tools; the executor re-validates anything time-sensitive.
func validateActionPayload(kind string, p actionPayload) error {
	switch kind {
	case "gmail_send", "gmail_reply":
		to := strings.TrimSpace(p.To)
		addr, err := mail.ParseAddress(to)
		if err != nil || addr.Address != to || strings.ContainsAny(to, "<>\",; ") ||
			!validConnectorLine(to, 254) || !validConnectorLine(p.Subject, 998) ||
			strings.TrimSpace(p.Body) == "" || utf8.RuneCountInString(p.Body) > 16000 {
			return errInvalid
		}
		if kind == "gmail_reply" {
			if !googleMessageID.MatchString(p.ReplyToID) || p.Thread == "" {
				return errInvalid
			}
		}
	case "gmail_modify":
		if !googleMessageID.MatchString(p.MessageID) {
			return errInvalid
		}
		switch p.MailAction {
		case "star", "unstar", "read", "unread", "archive", "unarchive":
		default:
			return errInvalid
		}
	case "calendar_event":
		start, e1 := time.Parse(time.RFC3339, p.Start)
		end, e2 := time.Parse(time.RFC3339, p.End)
		if e1 != nil || e2 != nil || !end.After(start) || end.Sub(start) > 31*24*time.Hour ||
			!validConnectorLine(p.Title, 480) {
			return errInvalid
		}
	default:
		return errInvalid
	}
	return nil
}

// actionSummary renders the one-line description shown in lists and to the
// model after proposing.
func actionSummary(kind string, p actionPayload) string {
	switch kind {
	case "gmail_send":
		return fmt.Sprintf("发送邮件给 %s：%s", p.To, clipRunes(p.Subject, 80))
	case "gmail_reply":
		return fmt.Sprintf("回复邮件「%s」给 %s", clipRunes(p.Subject, 80), p.To)
	case "gmail_modify":
		return fmt.Sprintf("邮件 %s… 执行 %s", p.MessageID[:min(8, len(p.MessageID))], p.MailAction)
	case "calendar_event":
		return fmt.Sprintf("新建日程「%s」%s → %s", clipRunes(p.Title, 80), p.Start, p.End)
	}
	return kind
}
