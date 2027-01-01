package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"golang.org/x/oauth2"
	gmail "google.golang.org/api/gmail/v1"
	"google.golang.org/api/option"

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
	gmailDigestSchema    = json.RawMessage(`{"type":"object","properties":{"account":{"type":"string","description":"Connection ID from google_accounts; optional when only one Gmail account exists"},"hours":{"type":"integer","description":"Look-back window in hours, 1-168; defaults to 24"},"query":{"type":"string","description":"Optional extra Gmail search terms ANDed with the window, e.g. \"is:unread\" or \"from:boss@example.com\""}},"additionalProperties":false}`)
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

type gmailDigestArgs struct {
	Account string `json:"account"`
	Hours   int    `json:"hours"`
	Query   string `json:"query"`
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
		if !validID.MatchString(account) {
			return grantRecord{}, errInvalid
		}
		for _, rec := range match {
			if rec.Account.ID == account {
				return rec, nil
			}
		}
		return grantRecord{}, &connectionRequired{Kind: kind, Mode: "read", Account: account, Reason: "missing"}
	}
	if len(match) == 0 {
		return grantRecord{}, &connectionRequired{Kind: kind, Mode: "read", Reason: "missing"}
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
		return nil, &connectionRequired{Kind: kind, Mode: "read", Account: rec.Account.ID, Reason: "expired"}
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

// digestCategoryOrder keeps actionable categories first and bulk categories
// last when formatMailDigest lays out the grouped result.
var digestCategoryOrder = []string{"求职", "工作", "财务", "出行", "安全", "个人", "资讯", "社交", "论坛", "推广", "其他"}

const (
	digestMaxHours   = 168
	digestBodyFetch  = 4 // full bodies are fetched only for the top-priority mails
	digestBodyRunes  = 1200
	digestPreviewRun = 160
)

// openGmailMailbox resolves the owner's Gmail connection once, refreshes the
// OAuth token if expired (serialized per account), builds one Gmail service
// client, and loads owner mail rules for reuse across batch operations.
func (s *server) openGmailMailbox(ctx context.Context, owner int64, account string) (mailbox, context.Context, error) {
	rec, err := s.googleConn(ctx, owner, "gmail", account)
	if err != nil {
		return mailbox{}, ctx, err
	}
	g := s.googleApps
	gctx := context.WithValue(ctx, oauth2.HTTPClient, g.client)
	rec, err = g.refresh(gctx, owner, rec)
	if errors.Is(err, errGoogleLogin) {
		return mailbox{}, gctx, &connectionRequired{Kind: "gmail", Mode: "read", Account: rec.Account.ID, Reason: "expired"}
	}
	if err != nil {
		return mailbox{}, gctx, err
	}
	service, err := gmail.NewService(gctx, option.WithHTTPClient(g.authorized(rec.Token)))
	if err != nil {
		return mailbox{}, gctx, err
	}
	box := mailbox{api: service, rec: rec, owner: owner}
	if st, ok := s.store.(*store); ok {
		if rules, e := st.mailRules(ctx, owner); e == nil {
			box.rules = rules
		}
	}
	return box, gctx, nil
}

// gmailDigest collects mail received inside the look-back window, groups it
// by the shared mailtext triage labels and attaches short body excerpts for
// the highest-priority items. The chat model turns this data into the user
// facing summary; nothing here calls a model itself.
func (s *server) gmailDigest(ctx context.Context, owner int64, args gmailDigestArgs) (string, error) {
	hours := args.Hours
	if hours == 0 {
		hours = 24
	}
	if hours < 1 || hours > digestMaxHours {
		return "", errors.New("hours must be between 1 and 168")
	}
	if q := strings.TrimSpace(args.Query); q != "" {
		if !validConnectorLine(q, 512) {
			return "", errInvalid
		}
	}
	query := fmt.Sprintf("in:inbox after:%d", time.Now().Add(-time.Duration(hours)*time.Hour).Unix())
	if q := strings.TrimSpace(args.Query); q != "" {
		query += " " + q
	}
	box, gctx, err := s.openGmailMailbox(ctx, owner, args.Account)
	if err != nil {
		return "", err
	}
	page, err := box.list(gctx, connectorRequest{Query: query})
	if err != nil {
		return "", err
	}
	if len(page.Items) == 0 {
		return fmt.Sprintf("No mail in the inbox during the last %d hours.", hours), nil
	}
	// Reuse the single authorized mailbox to fetch high-priority full bodies
	// concurrently (bounded by digestBodyFetch), preserving original list order
	// and isolating per-message errors without repeating OAuth refresh or DB lookups.
	bodies := map[string]string{}
	var candidates []string
	for _, m := range page.Items {
		if m.Priority == "高" {
			candidates = append(candidates, m.ID)
		}
	}
	for pos := 0; pos < len(candidates) && len(bodies) < digestBodyFetch && gctx.Err() == nil; {
		need := digestBodyFetch - len(bodies)
		end := min(len(candidates), pos+need)
		batch := candidates[pos:end]
		pos = end
		rows, errs := box.mailFullRows(gctx, batch)
		for i, id := range batch {
			if errs[i] == nil {
				if body := clipRunes(strings.TrimSpace(rows[i].Body), digestBodyRunes); body != "" {
					bodies[id] = body
				}
			}
		}
	}
	return formatMailDigest(page, bodies, hours), nil
}

func formatMailDigest(page mailPage, bodies map[string]string, hours int) string {
	groups := map[string][]mailRow{}
	for _, m := range page.Items {
		cat := m.Category
		if cat == "" {
			cat = "其他"
		}
		groups[cat] = append(groups[cat], m)
	}
	order := []string{}
	for _, cat := range digestCategoryOrder {
		if len(groups[cat]) > 0 {
			order = append(order, cat)
		}
	}
	var extra []string
	for cat := range groups {
		if !slices.Contains(order, cat) {
			extra = append(extra, cat)
		}
	}
	sort.Strings(extra)
	order = append(order, extra...)
	var b strings.Builder
	fmt.Fprintf(&b, "Gmail digest, last %d hours: %d messages grouped by category.\n", hours, len(page.Items))
	for _, cat := range order {
		items := groups[cat]
		fmt.Fprintf(&b, "\n## %s (%d)\n", cat, len(items))
		for _, m := range items {
			flags := []string{m.Priority}
			if m.Unread {
				flags = append(flags, "unread")
			}
			if m.Starred {
				flags = append(flags, "starred")
			}
			fmt.Fprintf(&b, "- id=%s [%s] %s | %s | %s\n  %s\n", m.ID, strings.Join(flags, ","), mailWhen(m.Received), m.From, m.Subject, clipRunes(m.Preview, digestPreviewRun))
			if body := bodies[m.ID]; body != "" {
				fmt.Fprintf(&b, "  excerpt: %s\n", clipRunes(strings.Join(strings.Fields(body), " "), digestBodyRunes))
			}
		}
	}
	if page.Next != "" {
		b.WriteString("\n(more mail exists beyond the first page; narrow hours or add a query)\n")
	}
	b.WriteString("Summarize by category, lead with 高 priority items and anything needing a reply or decision; call gmail_read for full bodies when the excerpt is not enough.\n")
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
			Run: toolArgs(func(ctx context.Context, _ struct{}) (string, error) {
				rows, err := s.googleApps.db.connectionList(ctx, owner, "")
				if err != nil {
					return "", err
				}
				if len(rows) == 0 {
					return "No Google accounts are connected; ask the user to connect one in the app.", nil
				}
				return formatAccounts(rows), nil
			}),
		},
		{
			Name:        "gmail_search",
			Description: searchDescription,
			Parameters:  gmailSearchSchema,
			ReadOnly:    true,
			Run: toolArgs(func(ctx context.Context, args gmailSearchArgs) (string, error) {
				out, err := s.googleRead(ctx, owner, "gmail", args.Account, "list", connectorRequest{Query: args.Query})
				if err != nil {
					return "", err
				}
				return formatMailPage(out.(mailPage), triage), nil
			}),
		},
		{
			Name:        "gmail_read",
			Description: "Read one Gmail message by ID from gmail_search, including its text body.",
			Parameters:  gmailReadSchema,
			ReadOnly:    true,
			Run: toolArgs(func(ctx context.Context, args gmailReadArgs) (string, error) {
				if args.ID == "" {
					return "", errInvalid
				}
				out, err := s.googleRead(ctx, owner, "gmail", args.Account, "get", connectorRequest{ID: args.ID})
				if err != nil {
					return "", err
				}
				return formatMailRow(out.(mailRow), triage), nil
			}),
		},
		{
			Name:        "gmail_digest",
			Description: "Build a categorized digest of recent Gmail mail for summarization: groups inbox messages received in the last N hours (default 24) by category (求职/工作/财务/出行/安全/个人/资讯/社交/论坛/推广/其他) with priority 高/中/低, snippets, and short body excerpts for the highest-priority items. Use this for periodic mail summaries instead of calling gmail_search repeatedly.",
			Parameters:  gmailDigestSchema,
			ReadOnly:    true,
			Run: toolArgs(func(ctx context.Context, args gmailDigestArgs) (string, error) {
				return s.gmailDigest(ctx, owner, args)
			}),
		},
		{
			Name:        "google_calendar",
			Description: "List events on the user's primary Google Calendar between start and end (RFC 3339, at most 32 days; defaults to the next seven days).",
			Parameters:  calendarSchema,
			ReadOnly:    true,
			Run: toolArgs(func(ctx context.Context, args calendarArgs) (string, error) {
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
			}),
		},
	}
}
