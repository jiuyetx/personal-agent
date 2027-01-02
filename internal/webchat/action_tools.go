package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"personal-agent/internal/chat"
)

// Agent-facing action proposals. These tools never touch Google write APIs:
// they validate the request, seal it into webchat.actions as pending, and the
// owner approves or cancels it in the app. That keeps every external write
// behind an explicit human confirmation.
var (
	gmailSendSchema          = json.RawMessage(`{"type":"object","properties":{"account":{"type":"string","description":"Gmail connection ID from google_accounts; optional when only one Gmail account exists"},"to":{"type":"string","description":"Recipient email address"},"subject":{"type":"string","description":"Subject line"},"body":{"type":"string","description":"Plain-text body"},"reply_to":{"type":"string","description":"Optional Gmail message ID to reply to; resolves recipient, subject and thread automatically"}},"required":["to","subject","body"],"additionalProperties":false}`)
	calendarEventSchema      = json.RawMessage(`{"type":"object","properties":{"account":{"type":"string","description":"Calendar connection ID from google_accounts; optional when only one exists"},"title":{"type":"string","description":"Event title"},"start":{"type":"string","description":"Start time, RFC 3339 with timezone"},"end":{"type":"string","description":"End time, RFC 3339 with timezone"}},"required":["title","start","end"],"additionalProperties":false}`)
	gmailModifySchema        = json.RawMessage(`{"type":"object","properties":{"account":{"type":"string","description":"Gmail connection ID from google_accounts; optional when only one Gmail account exists"},"message_id":{"type":"string","description":"Gmail message ID from gmail_search or gmail_read"},"action":{"type":"string","enum":["star","unstar","read","unread","archive","unarchive"],"description":"Label change to apply after approval"}},"required":["message_id","action"],"additionalProperties":false}`)
	calendarUpdateSchema     = json.RawMessage(`{"type":"object","properties":{"account":{"type":"string","description":"Calendar connection ID from google_accounts; optional when only one exists"},"event_id":{"type":"string","description":"Google Calendar event ID to reschedule"},"title":{"type":"string","description":"Optional updated title"},"start":{"type":"string","description":"New start time, RFC 3339 with timezone"},"end":{"type":"string","description":"New end time, RFC 3339 with timezone"}},"required":["event_id","start","end"],"additionalProperties":false}`)
	calendarCancelSchema     = json.RawMessage(`{"type":"object","properties":{"account":{"type":"string","description":"Calendar connection ID from google_accounts; optional when only one exists"},"event_id":{"type":"string","description":"Google Calendar event ID to cancel"},"title":{"type":"string","description":"Optional event title for user summary"}},"required":["event_id"],"additionalProperties":false}`)
	calendarFreeSlotsSchema  = json.RawMessage(`{"type":"object","properties":{"account":{"type":"string","description":"Calendar connection ID from google_accounts; optional when only one exists"},"start":{"type":"string","description":"Window start, RFC 3339 with timezone"},"end":{"type":"string","description":"Window end, RFC 3339 with timezone"},"min_minutes":{"type":"integer","minimum":15,"maximum":480,"description":"Minimum free slot length in minutes (default 30)"}},"required":["start","end"],"additionalProperties":false}`)
	iosReminderProposeSchema = json.RawMessage(`{"type":"object","properties":{"title":{"type":"string","description":"Reminder title"},"due_at":{"type":"string","description":"Optional due time in RFC 3339 with timezone"},"list":{"type":"string","description":"Optional iOS Reminders list name"},"notes":{"type":"string","description":"Optional reminder notes"}},"required":["title"],"additionalProperties":false}`)
)

type calendarUpdateArgs struct {
	Account string `json:"account"`
	EventID string `json:"event_id"`
	Title   string `json:"title"`
	Start   string `json:"start"`
	End     string `json:"end"`
}

type calendarCancelArgs struct {
	Account string `json:"account"`
	EventID string `json:"event_id"`
	Title   string `json:"title"`
}

type calendarFreeSlotsArgs struct {
	Account    string `json:"account"`
	Start      string `json:"start"`
	End        string `json:"end"`
	MinMinutes int    `json:"min_minutes"`
}

type iosReminderProposeArgs struct {
	Title string `json:"title"`
	DueAt string `json:"due_at"`
	List  string `json:"list"`
	Notes string `json:"notes"`
}

type gmailSendArgs struct {
	Account string `json:"account"`
	To      string `json:"to"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
	ReplyTo string `json:"reply_to"`
}

type calendarEventArgs struct {
	Account string `json:"account"`
	Title   string `json:"title"`
	Start   string `json:"start"`
	End     string `json:"end"`
}

type gmailModifyArgs struct {
	Account   string `json:"account"`
	MessageID string `json:"message_id"`
	Action    string `json:"action"`
}

// proposeAction validates and stores one pending action for owner approval.
// source records where the proposal came from (conversation id or task).
func (s *server) proposeAction(ctx context.Context, owner int64, source, kind string, p actionPayload) (string, error) {
	st, ok := s.store.(*store)
	if !ok {
		return "", errors.New("store unavailable")
	}
	if err := validateActionPayload(kind, p); err != nil {
		return "", err
	}
	id := randomID()
	sealed, err := st.actionSeal(owner, id, p)
	if err != nil {
		return "", err
	}
	row, err := st.actionCreateTainted(ctx, owner, id, kind, actionSummary(kind, p), source, sealed, isTurnTainted(ctx))
	if err != nil {
		return "", err
	}
	s.notifyApproval(owner, row.ID)
	return fmt.Sprintf("已提交待确认操作 %s（%s）。它不会自动执行，用户需要在 App 的「待确认」中批准。", row.ID, row.Summary), nil
}

// manageConn resolves the target connection and requires manage permission,
// since every proposed action writes to Google.
func (s *server) manageConn(ctx context.Context, owner int64, kind, account string) (grantRecord, error) {
	rec, err := s.googleConn(ctx, owner, kind, account)
	if err != nil {
		var required *connectionRequired
		if errors.As(err, &required) {
			required.Mode = "manage"
		}
		return rec, err
	}
	if rec.Account.Mode != "manage" {
		return rec, &connectionRequired{Kind: kind, Mode: "manage", Account: rec.Account.ID, Reason: "upgrade"}
	}
	return rec, nil
}

// actionTools returns the proposal tools. Pure iOS reminder proposals are
// exposed even when Google connectors are not configured; Google proposal tools
// join when s.googleApps != nil.
func (s *server) actionTools(owner int64, conversation string) []chat.Tool {
	if _, ok := s.store.(*store); !ok {
		return nil
	}
	pendingNote := "The action is queued for user approval in the app; it does NOT execute until the user approves it there. Tell the user to check 待确认."
	tools := []chat.Tool{
		{
			Name:        "ios_reminder_propose",
			Description: "Propose creating a native iOS Reminder on the user's iPhone for user approval. " + pendingNote,
			Parameters:  iosReminderProposeSchema,
			Run: toolArgs(func(ctx context.Context, args iosReminderProposeArgs) (string, error) {
				p := actionPayload{
					Title:        strings.TrimSpace(args.Title),
					DueAt:        strings.TrimSpace(args.DueAt),
					ReminderList: strings.TrimSpace(args.List),
					Notes:        strings.TrimSpace(args.Notes),
				}
				return s.proposeAction(ctx, owner, conversation, "ios_reminder_create", p)
			}),
		},
	}
	if s.googleApps == nil {
		return tools
	}
	tools = append(tools,
		chat.Tool{
			Name:        "google_calendar_free_slots",
			Description: "Compute exact minute-level free time slots on the user's primary Google Calendar within a time window.",
			Parameters:  calendarFreeSlotsSchema,
			ReadOnly:    true,
			Concurrent:  true,
			Run: toolArgs(func(ctx context.Context, args calendarFreeSlotsArgs) (string, error) {
				ws, e1 := time.Parse(time.RFC3339, args.Start)
				we, e2 := time.Parse(time.RFC3339, args.End)
				if e1 != nil || e2 != nil || !we.After(ws) || we.Sub(ws) > 14*24*time.Hour {
					return "", errInvalid
				}
				out, err := s.googleRead(ctx, owner, "calendar", args.Account, "list", connectorRequest{Start: args.Start, End: args.End})
				if err != nil {
					return "", err
				}
				page := out.(agendaPage)
				minMin := args.MinMinutes
				if minMin <= 0 {
					minMin = 30
				}
				slots := calendarFreeSlots(ws, we, page.Items, time.Duration(minMin)*time.Minute)
				if len(slots) == 0 {
					return "No free slots found in the requested window.", nil
				}
				var b strings.Builder
				for _, sl := range slots {
					fmt.Fprintf(&b, "- %s → %s (%d 分钟)\n", sl.Start, sl.End, sl.DurationMin)
				}
				return strings.TrimSuffix(b.String(), "\n"), nil
			}),
		},
		chat.Tool{
			Name:        "calendar_update_propose",
			Description: "Propose rescheduling an existing Google Calendar event for user approval. Self-conflicts are excluded automatically. " + pendingNote,
			Parameters:  calendarUpdateSchema,
			Run: toolArgs(func(ctx context.Context, args calendarUpdateArgs) (string, error) {
				rec, err := s.manageConn(ctx, owner, "calendar", args.Account)
				if err != nil {
					return "", err
				}
				p := actionPayload{Account: rec.Account.ID, EventID: strings.TrimSpace(args.EventID), Title: strings.TrimSpace(args.Title), Start: args.Start, End: args.End}
				return s.proposeAction(ctx, owner, conversation, "calendar_update", p)
			}),
		},
		chat.Tool{
			Name:        "calendar_cancel_propose",
			Description: "Propose cancelling an existing Google Calendar event for user approval. " + pendingNote,
			Parameters:  calendarCancelSchema,
			Run: toolArgs(func(ctx context.Context, args calendarCancelArgs) (string, error) {
				rec, err := s.manageConn(ctx, owner, "calendar", args.Account)
				if err != nil {
					return "", err
				}
				p := actionPayload{Account: rec.Account.ID, EventID: strings.TrimSpace(args.EventID), Title: strings.TrimSpace(args.Title)}
				return s.proposeAction(ctx, owner, conversation, "calendar_cancel", p)
			}),
		},
		chat.Tool{
			Name:        "gmail_send",
			Description: "Propose sending a Gmail message (or reply, when reply_to is set) for user approval. Nothing is sent until the user approves in the app. " + pendingNote,
			Parameters:  gmailSendSchema,
			Run: toolArgs(func(ctx context.Context, args gmailSendArgs) (string, error) {
				rec, err := s.manageConn(ctx, owner, "gmail", args.Account)
				if err != nil {
					return "", err
				}
				p := actionPayload{Account: rec.Account.ID, To: strings.TrimSpace(args.To),
					Subject: strings.TrimSpace(args.Subject), Body: args.Body}
				kind := "gmail_send"
				if id := strings.TrimSpace(args.ReplyTo); id != "" {
					out, err := s.googleRead(ctx, owner, "gmail", rec.Account.ID, "get", connectorRequest{ID: id})
					if err != nil {
						return "", err
					}
					row := out.(mailRow)
					if row.ReplyTo == "" {
						return "", errors.New("this message has no reply address")
					}
					p.To = row.ReplyTo
					p.Subject = row.Subject
					if !strings.HasPrefix(strings.ToLower(p.Subject), "re:") {
						p.Subject = "Re: " + p.Subject
					}
					p.ReplyToID = row.ID
					p.Thread = row.thread
					if mailReference.MatchString(row.reference) {
						p.Reference = row.reference
					}
					kind = "gmail_reply"
				}
				return s.proposeAction(ctx, owner, conversation, kind, p)
			}),
		},
		chat.Tool{
			Name:        "calendar_event",
			Description: "Propose creating an event on the user's primary Google Calendar for user approval. Conflicting slots are rejected at approval time unless the user forces them. " + pendingNote,
			Parameters:  calendarEventSchema,
			Run: toolArgs(func(ctx context.Context, args calendarEventArgs) (string, error) {
				rec, err := s.manageConn(ctx, owner, "calendar", args.Account)
				if err != nil {
					return "", err
				}
				p := actionPayload{Account: rec.Account.ID, Title: strings.TrimSpace(args.Title), Start: args.Start, End: args.End}
				return s.proposeAction(ctx, owner, conversation, "calendar_event", p)
			}),
		},
		chat.Tool{
			Name:        "gmail_modify",
			Description: "Propose a Gmail label change (star/read/archive etc.) for user approval. " + pendingNote,
			Parameters:  gmailModifySchema,
			Run: toolArgs(func(ctx context.Context, args gmailModifyArgs) (string, error) {
				rec, err := s.manageConn(ctx, owner, "gmail", args.Account)
				if err != nil {
					return "", err
				}
				p := actionPayload{Account: rec.Account.ID, MessageID: args.MessageID, MailAction: args.Action}
				return s.proposeAction(ctx, owner, conversation, "gmail_modify", p)
			}),
		},
	)
	return tools
}
