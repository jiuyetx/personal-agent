package webchat

import (
	"context"
	"encoding/base64"
	"errors"
	"html"
	"mime"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	gmail "google.golang.org/api/gmail/v1"
	"google.golang.org/api/googleapi"

	"personal-agent/internal/mailtext"
)

var googleMessageID = regexp.MustCompile("^[0-9a-fA-F]{1,64}$")
var mailReference = regexp.MustCompile(`^<[a-zA-Z0-9._+%-]+@[a-zA-Z0-9.-]+>$`)

type mailbox struct {
	api     *gmail.Service
	rec     grantRecord
	owner   int64
	session string
	rules   []mailRuleRow
}
type mailAttachmentMeta struct {
	ID        string `json:"id"`
	Filename  string `json:"filename"`
	MediaType string `json:"media_type"`
	Size      int64  `json:"size"`
}

type mailRow struct {
	ID                     string               `json:"id"`
	From                   string               `json:"from"`
	Subject                string               `json:"subject"`
	Preview                string               `json:"preview"`
	Body                   string               `json:"body,omitempty"`
	ReplyTo                string               `json:"reply_to,omitempty"`
	Received               int64                `json:"received"`
	Unread                 bool                 `json:"unread"`
	Starred                bool                 `json:"starred"`
	Inbox                  bool                 `json:"inbox"`
	Category               string               `json:"category"`
	Priority               string               `json:"priority"`
	Attachments            []mailAttachmentMeta `json:"attachments,omitempty"`
	thread, reference      string
	history                uint64
	important, promotional bool
}
type mailPage struct {
	Items []mailRow `json:"items"`
	Next  string    `json:"next"`
}

func (b mailbox) get(ctx context.Context, id string, full bool) (mailRow, error) {
	if !googleMessageID.MatchString(id) {
		return mailRow{}, errInvalid
	}
	q := b.api.Users.Messages.Get("me", id)
	if full {
		q.Format("full")
	} else {
		q.Format("metadata").MetadataHeaders("From", "Subject", "Reply-To", "Message-ID")
	}
	m, err := q.Context(ctx).Do()
	if err != nil {
		return mailRow{}, err
	}
	if m.Id != id {
		return mailRow{}, errModel
	}
	header := func(k string) string { return mailtext.Clean(mailtext.Header(m, k), 300) }
	row := mailRow{ID: id, history: m.HistoryId, From: header("From"), Subject: header("Subject"), Preview: mailtext.Clean(html.UnescapeString(m.Snippet), 300),
		Received: m.InternalDate, Unread: slices.Contains(m.LabelIds, "UNREAD"), Starred: slices.Contains(m.LabelIds, "STARRED"),
		Inbox: slices.Contains(m.LabelIds, "INBOX"), thread: m.ThreadId, reference: header("Message-ID")}
	label := mailtext.Classify(m)
	row.Category, row.Priority = label.Category, label.Priority
	// Promotional offers often contain urgency keywords. Never alert on them.
	row.important = slices.Contains(m.LabelIds, "IMPORTANT")
	row.promotional = slices.Contains(m.LabelIds, "CATEGORY_PROMOTIONS")
	if row.promotional {
		row.Category, row.Priority = "推广", "低"
	}
	// An explicit owner rule beats both the heuristic and the promotions guard.
	row.Category = applyMailRules(b.rules, row.From, row.Subject, m.Snippet, row.Category)
	target := header("Reply-To")
	if target == "" {
		target = row.From
	}
	if a, e := mail.ParseAddress(target); e == nil {
		row.ReplyTo = a.Address
	}
	if full {
		row.Body = mailtext.Text(m)
		if row.Body == "" {
			row.Body = "这封邮件没有可显示的正文。"
		}
		row.Attachments = collectGmailAttachments(m.Payload)
	}
	return row, nil
}

const maxMailAttachmentsListed = 16

func collectGmailAttachments(part *gmail.MessagePart) []mailAttachmentMeta {
	var out []mailAttachmentMeta
	var walk func(*gmail.MessagePart, int)
	walk = func(p *gmail.MessagePart, depth int) {
		if p == nil || depth > 16 || len(out) >= maxMailAttachmentsListed {
			return
		}
		if p.Body != nil && p.Body.AttachmentId != "" && validGmailAttachmentID.MatchString(p.Body.AttachmentId) {
			filename := sanitizeIngestFilename(p.Filename)
			mediaType := sanitizeIngestMediaType(p.MimeType)
			if filename != "" || mediaType != "" {
				out = append(out, mailAttachmentMeta{
					ID:        p.Body.AttachmentId,
					Filename:  filename,
					MediaType: mediaType,
					Size:      p.Body.Size,
				})
			}
		}
		for _, child := range p.Parts {
			walk(child, depth+1)
		}
	}
	walk(part, 0)
	return out
}

func (b mailbox) readAttachment(ctx context.Context, messageID, attachmentID string) (extractedAttachment, error) {
	if !googleMessageID.MatchString(messageID) || !validGmailAttachmentID.MatchString(attachmentID) {
		return extractedAttachment{}, errInvalid
	}
	msg, err := b.api.Users.Messages.Get("me", messageID).Format("full").Context(ctx).Do()
	if err != nil {
		return extractedAttachment{}, err
	}
	if msg.Id != messageID {
		return extractedAttachment{}, errModel
	}
	var matched *mailAttachmentMeta
	for _, meta := range collectGmailAttachments(msg.Payload) {
		if meta.ID == attachmentID {
			m := meta
			matched = &m
			break
		}
	}
	if matched == nil {
		return extractedAttachment{}, errMissing
	}
	if matched.Size < 0 {
		return extractedAttachment{}, errInvalid
	}
	if matched.Size > attachmentMaxRawBytes {
		return extractedAttachment{}, errAttachmentTooLarge
	}
	body, err := b.api.Users.Messages.Attachments.Get("me", messageID, attachmentID).Context(ctx).Do()
	if err != nil {
		return extractedAttachment{}, err
	}
	if body == nil || body.Data == "" {
		return extractedAttachment{}, errInvalid
	}
	maxEncoded := base64.RawURLEncoding.EncodedLen(attachmentMaxRawBytes) + 64
	if len(body.Data) > maxEncoded {
		return extractedAttachment{}, errAttachmentTooLarge
	}
	raw, err := decodeGmailBase64(body.Data)
	if err != nil {
		return extractedAttachment{}, errInvalid
	}
	return extractSafeAttachment(matched.Filename, matched.MediaType, raw)
}

func decodeGmailBase64(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if raw, err := base64.URLEncoding.DecodeString(s); err == nil {
		return raw, nil
	}
	return base64.RawURLEncoding.DecodeString(s)
}

func (b mailbox) list(ctx context.Context, in connectorRequest) (mailPage, error) {
	var result mailPage
	if len(in.Query) > 1024 || len(in.Page) > 2048 {
		return result, errInvalid
	}
	q := b.api.Users.Messages.List("me").Q(in.Query).MaxResults(15)
	if in.Page != "" {
		q.PageToken(in.Page)
	}
	items, err := q.Context(ctx).Do()
	if err != nil {
		return result, err
	}
	result.Next = items.NextPageToken
	result.Items, err = b.mailRows(ctx, items.Messages)
	return result, err
}

func (b mailbox) mailRows(ctx context.Context, messages []*gmail.Message) ([]mailRow, error) {
	rows := make([]mailRow, len(messages))
	problems := make([]error, len(rows))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i, m := range messages {
		if m == nil {
			problems[i] = errModel
			continue
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			problems[i] = ctx.Err()
			continue
		}
		idx, msgID := i, m.Id
		wg.Go(func() {
			defer func() {
				if recover() != nil {
					problems[idx] = errModel
				}
				<-slots
			}()
			rows[idx], problems[idx] = b.get(ctx, msgID, false)
		})
	}
	wg.Wait()
	out := []mailRow{}
	for i, e := range problems {
		var api *googleapi.Error
		if errors.As(e, &api) && api.Code == 404 {
			continue
		}
		if e != nil {
			return nil, e
		}
		out = append(out, rows[i])
	}
	return out, nil
}

// mailFullRows fetches full message bodies for the given IDs using bounded
// concurrency (at most digestBodyFetch concurrent Gmail requests), preserving
// original order and isolating per-message errors and panics.
func (b mailbox) mailFullRows(ctx context.Context, ids []string) ([]mailRow, []error) {
	rows := make([]mailRow, len(ids))
	problems := make([]error, len(ids))
	if len(ids) == 0 {
		return rows, problems
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, digestBodyFetch)
	for i, id := range ids {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			problems[i] = ctx.Err()
			continue
		}
		idx, msgID := i, id
		wg.Go(func() {
			defer func() {
				if recover() != nil {
					problems[idx] = errModel
				}
				<-slots
			}()
			rows[idx], problems[idx] = b.get(ctx, msgID, true)
		})
	}
	wg.Wait()
	return rows, problems
}

func (b mailbox) modify(ctx context.Context, id, action string) (mailRow, error) {
	if !googleMessageID.MatchString(id) {
		return mailRow{}, errInvalid
	}
	change := &gmail.ModifyMessageRequest{}
	switch action {
	case "star":
		change.AddLabelIds = []string{"STARRED"}
	case "unstar":
		change.RemoveLabelIds = []string{"STARRED"}
	case "read":
		change.RemoveLabelIds = []string{"UNREAD"}
	case "unread":
		change.AddLabelIds = []string{"UNREAD"}
	case "archive":
		change.RemoveLabelIds = []string{"INBOX"}
	case "unarchive":
		change.AddLabelIds = []string{"INBOX"}
	default:
		return mailRow{}, errInvalid
	}
	_, err := b.api.Users.Messages.Modify("me", id, change).Context(ctx).Do()
	if err != nil {
		return mailRow{}, err
	}
	return b.get(ctx, id, true)
}

type mailPreview struct {
	From                        string `json:"from"`
	To                          string `json:"to"`
	Subject                     string `json:"subject"`
	Body                        string `json:"body"`
	Ticket                      string `json:"ticket"`
	owner                       int64
	session, epoch, thread, ref string
	expires                     time.Time
}

func validConnectorLine(s string, limit int) bool {
	return strings.TrimSpace(s) != "" && len(s) <= limit && strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
	}) < 0
}

func (g *googlePlugin) prepare(ctx context.Context, b mailbox, in connectorRequest) (mailPreview, error) {
	p := mailPreview{From: b.rec.Account.Email, To: strings.TrimSpace(in.To), Subject: strings.TrimSpace(in.Subject), Body: strings.TrimSpace(in.Body),
		Ticket: opaque(), owner: b.owner, session: b.session, epoch: b.rec.Epoch, expires: time.Now().Add(5 * time.Minute)}
	if in.ID != "" {
		row, err := b.get(ctx, in.ID, false)
		if err != nil {
			return mailPreview{}, err
		}
		if row.ReplyTo != p.To || !googleMessageID.MatchString(row.thread) {
			return mailPreview{}, errInvalid
		}
		p.Subject = row.Subject
		if !strings.HasPrefix(strings.ToLower(p.Subject), "re:") {
			p.Subject = "Re: " + p.Subject
		}
		p.thread = row.thread
		if mailReference.MatchString(row.reference) {
			p.ref = row.reference
		}
	}
	addr, e := mail.ParseAddress(p.To)
	if e != nil || addr.Address != p.To || !validConnectorLine(p.To, 254) || strings.ContainsAny(p.To, "<>\",; ") ||
		!validConnectorLine(p.Subject, 998) || p.Body == "" || len(p.Body) > 16000 {
		return mailPreview{}, errInvalid
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for key, old := range g.previews {
		if old.session == p.session {
			delete(g.previews, key)
		}
	}
	if len(g.previews) >= 1024 {
		return mailPreview{}, errBusy
	}
	ticket := p.Ticket
	g.previews[ticket] = p
	time.AfterFunc(5*time.Minute, func() { g.mu.Lock(); delete(g.previews, ticket); g.mu.Unlock() })
	return p, nil
}

// Consume the exact preview once before I/O. An uncertain transport result
// requires checking Sent, never automatic resubmission. Restart expires tickets.
func (g *googlePlugin) send(ctx context.Context, b mailbox, ticket string) (any, error) {
	g.mu.Lock()
	p, ok := g.previews[ticket]
	if !ok || p.owner != b.owner || p.session != b.session || p.epoch != b.rec.Epoch || time.Now().After(p.expires) {
		g.mu.Unlock()
		return nil, errConflict
	}
	delete(g.previews, ticket)
	g.mu.Unlock()
	return sendPrepared(ctx, b, p)
}

// sendPrepared performs the actual Gmail send for a validated preview. Both
// the ticketed connector flow and approved agent actions end here.
func sendPrepared(ctx context.Context, b mailbox, p mailPreview) (any, error) {
	headers := []string{"From: " + p.From, "To: " + p.To, "Subject: " + mime.QEncoding.Encode("UTF-8", p.Subject),
		"Message-ID: <" + randomID() + "@personal-agent.invalid>", "MIME-Version: 1.0", "Content-Type: text/plain; charset=UTF-8", "Content-Transfer-Encoding: base64"}
	if p.ref != "" {
		headers = append(headers, "In-Reply-To: "+p.ref, "References: "+p.ref)
	}
	lines := []string{}
	for data := base64.StdEncoding.EncodeToString([]byte(p.Body)); len(data) > 0; {
		n := min(76, len(data))
		lines = append(lines, data[:n])
		data = data[n:]
	}
	raw := strings.Join(headers, "\r\n") + "\r\n\r\n" + strings.Join(lines, "\r\n") + "\r\n"
	m := &gmail.Message{ThreadId: p.thread, Raw: base64.RawURLEncoding.EncodeToString([]byte(raw))}
	result, e := b.api.Users.Messages.Send("me", m).Context(ctx).Do()
	if e != nil || result.Id == "" {
		return nil, context.DeadlineExceeded
	}
	return map[string]string{"id": result.Id}, nil
}
