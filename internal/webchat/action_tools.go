package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"personal-agent/internal/chat"
)

// Agent-facing action proposals. These tools never touch Google write APIs:
// they validate the request, seal it into webchat.actions as pending, and the
// owner approves or cancels it in the app. That keeps every external write
// behind an explicit human confirmation.
var (
	gmailSendSchema     = json.RawMessage(`{"type":"object","properties":{"account":{"type":"string","description":"Gmail connection ID from google_accounts; optional when only one Gmail account exists"},"to":{"type":"string","description":"Recipient email address"},"subject":{"type":"string","description":"Subject line"},"body":{"type":"string","description":"Plain-text body"},"reply_to":{"type":"string","description":"Optional Gmail message ID to reply to; resolves recipient, subject and thread automatically"}},"required":["to","subject","body"],"additionalProperties":false}`)
	calendarEventSchema = json.RawMessage(`{"type":"object","properties":{"account":{"type":"string","description":"Calendar connection ID from google_accounts; optional when only one exists"},"title":{"type":"string","description":"Event title"},"start":{"type":"string","description":"Start time, RFC 3339 with timezone"},"end":{"type":"string","description":"End time, RFC 3339 with timezone"}},"required":["title","start","end"],"additionalProperties":false}`)
	gmailModifySchema   = json.RawMessage(`{"type":"object","properties":{"account":{"type":"string","description":"Gmail connection ID from google_accounts; optional when only one Gmail account exists"},"message_id":{"type":"string","description":"Gmail message ID from gmail_search or gmail_read"},"action":{"type":"string","enum":["star","unstar","read","unread","archive","unarchive"],"description":"Label change to apply after approval"}},"required":["message_id","action"],"additionalProperties":false}`)
)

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
	row, err := st.actionCreate(ctx, owner, id, kind, actionSummary(kind, p), source, sealed)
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

// actionTools returns the proposal tools. They are only offered when Google
// connectors are configured and the store supports actions.
func (s *server) actionTools(owner int64, conversation string) []chat.Tool {
	if s.googleApps == nil {
		return nil
	}
	if _, ok := s.store.(*store); !ok {
		return nil
	}
	pendingNote := "The action is queued for user approval in the app; it does NOT execute until the user approves it there. Tell the user to check 待确认."
	return []chat.Tool{
		{
			Name:        "gmail_send",
			Description: "Propose sending a Gmail message (or reply, when reply_to is set) for user approval. Nothing is sent until the user approves in the app. " + pendingNote,
			Parameters:  gmailSendSchema,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args gmailSendArgs
				if decodeStrict(raw, &args) != nil {
					return "", errInvalid
				}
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
			},
		},
		{
			Name:        "calendar_event",
			Description: "Propose creating an event on the user's primary Google Calendar for user approval. Conflicting slots are rejected at approval time unless the user forces them. " + pendingNote,
			Parameters:  calendarEventSchema,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args calendarEventArgs
				if decodeStrict(raw, &args) != nil {
					return "", errInvalid
				}
				rec, err := s.manageConn(ctx, owner, "calendar", args.Account)
				if err != nil {
					return "", err
				}
				p := actionPayload{Account: rec.Account.ID, Title: strings.TrimSpace(args.Title), Start: args.Start, End: args.End}
				return s.proposeAction(ctx, owner, conversation, "calendar_event", p)
			},
		},
		{
			Name:        "gmail_modify",
			Description: "Propose a Gmail label change (star/read/archive etc.) for user approval. " + pendingNote,
			Parameters:  gmailModifySchema,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args gmailModifyArgs
				if decodeStrict(raw, &args) != nil {
					return "", errInvalid
				}
				rec, err := s.manageConn(ctx, owner, "gmail", args.Account)
				if err != nil {
					return "", err
				}
				p := actionPayload{Account: rec.Account.ID, MessageID: args.MessageID, MailAction: args.Action}
				return s.proposeAction(ctx, owner, conversation, "gmail_modify", p)
			},
		},
	}
}
