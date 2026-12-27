package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"personal-agent/internal/chat"
)

// Google connector tools run entirely on the server against the owner's
// encrypted connections, so they work for every chat client. They are
// read-only: sending mail, changing labels and creating events stay behind
// the connector UI's confirmation flow.
var (
	googleAccountsSchema = json.RawMessage(`{"type":"object","additionalProperties":false}`)
	gmailSearchSchema    = json.RawMessage(`{"type":"object","properties":{"account":{"type":"string","description":"Connection ID from google_accounts; optional when only one account of that kind exists"},"query":{"type":"string","description":"Gmail search query such as \"is:unread\" or \"from:boss@example.com\"; empty lists recent mail"}},"additionalProperties":false}`)
	gmailReadSchema      = json.RawMessage(`{"type":"object","properties":{"account":{"type":"string","description":"Connection ID from google_accounts; optional when only one Gmail account exists"},"id":{"type":"string","description":"Message ID from gmail_search"}},"required":["id"],"additionalProperties":false}`)
	calendarSchema       = json.RawMessage(`{"type":"object","properties":{"account":{"type":"string","description":"Connection ID from google_accounts; optional when only one calendar account exists"},"start":{"type":"string","description":"RFC 3339 range start; defaults to now"},"end":{"type":"string","description":"RFC 3339 range end; defaults to seven days later"}},"additionalProperties":false}`)
)

type googleAccountArgs struct {
	Account string `json:"account"`
}

type gmailSearchArgs struct {
	Account string `json:"account"`
	Query   string `json:"query"`
}

type gmailReadArgs struct {
	Account string `json:"account"`
	ID      string `json:"id"`
}

type calendarArgs struct {
	Account string `json:"account"`
	Start   string `json:"start"`
	End     string `json:"end"`
}

// googleConn resolves which saved connection a tool call targets. An explicit
// account ID wins; otherwise a single connection of that kind is used.
func (s *server) googleConn(ctx context.Context, owner int64, kind, account string) (grantRecord, error) {
	rows, err := s.googleApps.db.connectionList(ctx, owner, "")
	if err != nil {
		return grantRecord{}, err
	}
	var match []grantRecord
	for _, rec := range rows {
		if rec.Account.Kind == kind {
			match = append(match, rec)
		}
	}
	if account != "" {
		for _, rec := range match {
			if rec.Account.ID == account {
				return rec, nil
			}
		}
		return grantRecord{}, errors.New("no such " + kind + " connection; call google_accounts for valid IDs")
	}
	if len(match) == 0 {
		return grantRecord{}, errors.New("no " + kind + " account is connected; ask the user to connect one in the app")
	}
	if len(match) > 1 {
		var choices []string
		for _, rec := range match {
			choices = append(choices, rec.Account.Email+" ("+rec.Account.ID+")")
		}
		return grantRecord{}, fmt.Errorf("multiple %s accounts connected: %s; pass account", kind, strings.Join(choices, ", "))
	}
	return match[0], nil
}

// googleRead runs one read-only connector operation for the resolved account.
func (s *server) googleRead(ctx context.Context, owner int64, kind, account, op string, in connectorRequest) (any, error) {
	rec, err := s.googleConn(ctx, owner, kind, account)
	if err != nil {
		return nil, err
	}
	in.Account = rec.Account.ID
	gctx := context.WithValue(ctx, oauth2.HTTPClient, s.googleApps.client)
	out, err := s.connectorOperation(gctx, owner, "", op, in)
	if errors.Is(err, errGoogleLogin) {
		return nil, errors.New("Google authorization expired; ask the user to reconnect the account in the app")
	}
	return out, err
}

func formatAccounts(rows []grantRecord) string {
	var b strings.Builder
	b.WriteString("Connected Google accounts:\n")
	for _, rec := range rows {
		fmt.Fprintf(&b, "- %s <%s> mode=%s id=%s\n", rec.Account.Kind, rec.Account.Email, rec.Account.Mode, rec.Account.ID)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func mayNeedMail(q string) bool {
	q = strings.ToLower(q)
	for _, term := range []string{"邮件", "邮箱", "收件箱", "郵件", "信箱", "gmail", "email", "inbox", "unread mail"} {
		if strings.Contains(q, term) {
			return true
		}
	}
	return false
}

func mailWhen(ms int64) string {
	if ms <= 0 {
		return "unknown date"
	}
	return time.UnixMilli(ms).UTC().Format("01-02 15:04") + "Z"
}

func formatMailPage(page mailPage, triage bool) string {
	if len(page.Items) == 0 {
		return "No matching mail."
	}
	var b strings.Builder
	b.WriteString("Gmail results:\n")
	for _, m := range page.Items {
		var flags []string
		if triage {
			flags = append(flags, "category="+m.Category, "priority="+m.Priority)
		}
		if m.Unread {
			flags = append(flags, "unread")
		}
		if m.Starred {
			flags = append(flags, "starred")
		}
		if !m.Inbox {
			flags = append(flags, "not-in-inbox")
		}
		suffix := ""
		if len(flags) > 0 {
			suffix = " [" + strings.Join(flags, ",") + "]"
		}
		fmt.Fprintf(&b, "- id=%s | %s | %s | %s%s\n  %s\n", m.ID, mailWhen(m.Received), m.From, m.Subject, suffix, clipRunes(m.Preview, 160))
	}
	if page.Next != "" {
		b.WriteString("(more results available; refine the query)\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func formatMailRow(row mailRow, triage bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\nSubject: %s\nDate: %s\nid: %s", row.From, row.Subject, mailWhen(row.Received), row.ID)
	if triage {
		fmt.Fprintf(&b, "\nAgent category: %s, priority: %s", row.Category, row.Priority)
	}
	if row.Starred || row.Unread {
		var flags []string
		if row.Unread {
			flags = append(flags, "unread")
		}
		if row.Starred {
			flags = append(flags, "starred")
		}
		fmt.Fprintf(&b, " [%s]", strings.Join(flags, ","))
	}
	b.WriteString("\n\n")
	b.WriteString(clipRunes(strings.TrimSpace(row.Body), 6000))
	return b.String()
}

func shortEventTime(s string) string {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.Format("01-02 15:04")
	}
	return s // all-day events carry a plain date
}

func formatAgenda(page agendaPage) string {
	if len(page.Items) == 0 {
		return "No events in that range."
	}
	var b strings.Builder
	b.WriteString("Google Calendar events:\n")
	for _, ev := range page.Items {
		when := shortEventTime(ev.Start)
		if !ev.AllDay {
			when += " → " + shortEventTime(ev.End)
		} else {
			when += " (all day)"
		}
		fmt.Fprintf(&b, "- %s | %s", when, ev.Title)
		if ev.Location != "" {
			fmt.Fprintf(&b, " @ %s", ev.Location)
		}
		b.WriteString("\n")
	}
	if page.Next != "" {
		b.WriteString("(more events available; narrow the range)\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// googleTools returns the read-only Google connector tools. They are offered
// whenever the Google plugin is configured, regardless of chat client.
func (s *server) googleTools(owner int64, triage bool) []chat.Tool {
	searchDescription := "Search or list the user's Gmail. Query uses Gmail search syntax (e.g. \"is:unread\", \"from:boss@example.com\", \"subject:invoice\"); empty lists recent mail. Returns up to 15 messages with IDs for gmail_read."
	if triage {
		searchDescription += " Results include estimated category and priority (高/中/低). For high-priority unread mail use in:inbox is:unread and inspect priority, since Gmail is:important is a separate flag."
	}
	return []chat.Tool{
		{
			Name:        "google_accounts",
			Description: "List the user's connected Google accounts (Gmail and Google Calendar) with their connection IDs, emails and permission modes.",
			Parameters:  googleAccountsSchema,
			ReadOnly:    true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args struct{}
				if decodeStrict(raw, &args) != nil {
					return "", errInvalid
				}
				rows, err := s.googleApps.db.connectionList(ctx, owner, "")
				if err != nil {
					return "", err
				}
				if len(rows) == 0 {
					return "No Google accounts are connected; ask the user to connect one in the app.", nil
				}
				return formatAccounts(rows), nil
			},
		},
		{
			Name:        "gmail_search",
			Description: searchDescription,
			Parameters:  gmailSearchSchema,
			ReadOnly:    true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args gmailSearchArgs
				if decodeStrict(raw, &args) != nil {
					return "", errInvalid
				}
				out, err := s.googleRead(ctx, owner, "gmail", args.Account, "list", connectorRequest{Query: args.Query})
				if err != nil {
					return "", err
				}
				return formatMailPage(out.(mailPage), triage), nil
			},
		},
		{
			Name:        "gmail_read",
			Description: "Read one Gmail message by ID from gmail_search, including its text body.",
			Parameters:  gmailReadSchema,
			ReadOnly:    true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args gmailReadArgs
				if decodeStrict(raw, &args) != nil || args.ID == "" {
					return "", errInvalid
				}
				out, err := s.googleRead(ctx, owner, "gmail", args.Account, "get", connectorRequest{ID: args.ID})
				if err != nil {
					return "", err
				}
				return formatMailRow(out.(mailRow), triage), nil
			},
		},
		{
			Name:        "google_calendar",
			Description: "List events on the user's primary Google Calendar between start and end (RFC 3339, at most 32 days; defaults to the next seven days).",
			Parameters:  calendarSchema,
			ReadOnly:    true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args calendarArgs
				if decodeStrict(raw, &args) != nil {
					return "", errInvalid
				}
				start, end := args.Start, args.End
				if start == "" && end == "" {
					start = time.Now().UTC().Format(time.RFC3339)
					end = time.Now().UTC().Add(7 * 24 * time.Hour).Format(time.RFC3339)
				}
				if _, err := time.Parse(time.RFC3339, start); err != nil {
					return "", errors.New("start must be RFC 3339")
				}
				if _, err := time.Parse(time.RFC3339, end); err != nil {
					return "", errors.New("end must be RFC 3339")
				}
				out, err := s.googleRead(ctx, owner, "calendar", args.Account, "events", connectorRequest{Start: start, End: end})
				if err != nil {
					return "", err
				}
				return formatAgenda(out.(agendaPage)), nil
			},
		},
	}
}
