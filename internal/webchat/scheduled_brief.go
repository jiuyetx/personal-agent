package webchat

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"
	gmail "google.golang.org/api/gmail/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"

	"personal-agent/internal/mailtext"
	"personal-agent/internal/schedule"
)

const (
	gmailBriefKind = "gmail_brief"
	briefSpec      = "0 9,18 * * *"
)

// The sealed subscription fixes the selected grants, including the version of
// consent. Connecting another mailbox must never enlarge a running job.
type briefMailbox struct {
	ID, Epoch, Email string
}

type briefCheckpoint struct {
	History uint64
	Since   time.Time
}

type briefRun struct {
	progress map[string]briefCheckpoint
	used     []briefMailbox
}

func briefBinding(owner int64, id string) []byte {
	return fmt.Appendf(nil, "webchat/brief-progress/v1/%d/%s", owner, id)
}

func (s *store) createGmailBrief(ctx context.Context, owner int64, ids []string) (apiSchedule, error) {
	if len(ids) == 0 || len(ids) > 24 {
		return apiSchedule{}, errInvalid
	}
	grants, err := s.connectionList(ctx, owner, "")
	if err != nil {
		return apiSchedule{}, err
	}
	var content schedPayload
	var names []string
	for _, rec := range grants {
		a := rec.Account
		if a.Kind == "gmail" && slices.Contains(ids, a.ID) {
			content.Mail = append(content.Mail, briefMailbox{a.ID, rec.Epoch, a.Email})
			names = append(names, a.Email)
		}
	}
	if len(content.Mail) != len(ids) {
		return apiSchedule{}, errInvalid
	}
	content.Text = "Gmail 早晚报 · " + strings.Join(names, "、")
	now := time.Now()
	sch, err := schedule.Parse(briefSpec, now)
	if err != nil {
		return apiSchedule{}, err
	}
	next, ok := sch.First(now)
	if !ok {
		return apiSchedule{}, errInvalid
	}
	// Like a daily digest, keep untrusted excerpts out of the next interactive
	// model context. All conversations are visible in the single timeline.
	row, err := s.createScheduledPayload(ctx, owner, gmailBriefKind, briefSpec, randomID(), content, next)
	return apiSched(row, content.Text), err
}

func (s *store) checkBriefGrants(ctx context.Context, tx pgx.Tx, owner int64, used []briefMailbox) error {
	for _, a := range used {
		var sealed []byte
		if err := tx.QueryRow(ctx, `SELECT payload FROM webchat.google_connections WHERE owner_id=$1 AND id=$2 FOR SHARE`, owner, a.ID).Scan(&sealed); err != nil {
			return err
		}
		var rec grantRecord
		if s.openJSON(connectionAAD(owner, a.ID), sealed, &rec) != nil || rec.Account.Kind != "gmail" || rec.Account.Email != a.Email || rec.Epoch != a.Epoch {
			return errConflict
		}
	}
	return nil
}

// No network calls under a database lock. Check again before the model and
// in the final delivery transaction, including the exact scheduled slot.
func (s *store) briefState(ctx context.Context, owner int64, row schedRow, used []briefMailbox) (map[string]briefCheckpoint, error) {
	progress := make(map[string]briefCheckpoint)
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		var sealed []byte
		if err := tx.QueryRow(ctx, `SELECT brief_progress FROM webchat.scheduled
			WHERE owner_id=$1 AND id=$2 AND status='active' AND kind='gmail_brief' AND next_run_at=$3`, owner, row.ID, row.NextRunAt).Scan(&sealed); err != nil {
			return err
		}
		if sealed != nil && (s.openJSON(briefBinding(owner, row.ID), sealed, &progress) != nil || progress == nil) {
			return errDenied
		}
		return s.checkBriefGrants(ctx, tx, owner, used)
	})
	return progress, err
}

func previousBrief(at time.Time) time.Time {
	end := at.In(beijing)
	if end.Hour() == 9 {
		return end.Add(-15 * time.Hour)
	}
	return end.Add(-9 * time.Hour)
}

type inboxBrief struct {
	progress briefCheckpoint
	items    digestProgress
	reset    bool
	problem  string
}

func (s *server) fireGmailBrief(parent context.Context, db *store, owner int64, row schedRow, payload schedPayload, next time.Time, terminal string) {
	if len(payload.Mail) == 0 || len(payload.Mail) > 24 {
		_ = db.scheduledAdvance(parent, owner, row.ID, row.NextRunAt, next, "failed")
		return
	}
	ctx, stop := context.WithTimeout(parent, 100*time.Second)
	defer stop()
	progress, err := db.briefState(ctx, owner, row, nil)
	if err != nil {
		return
	}
	rules, err := db.mailRules(ctx, owner)
	if err != nil {
		return
	}
	boxes := make([]inboxBrief, len(payload.Mail))
	reads, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i, a := range payload.Mail {
		if ctx.Err() != nil {
			return
		}
		cp := progress[a.ID]
		if cp.Since.IsZero() {
			cp.Since = previousBrief(row.NextRunAt)
		}
		progress[a.ID] = cp
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			boxes[i] = s.readBriefInbox(reads, owner, a, cp, rules)
		})
	}
	wg.Wait()
	run := briefRun{progress: progress}
	for i, box := range boxes {
		if box.problem == "" {
			a := payload.Mail[i]
			run.used = append(run.used, a)
			progress[a.ID] = box.progress
		}
	}
	if _, err := db.briefState(ctx, owner, row, run.used); err != nil {
		return
	}
	report := s.briefReport(ctx, owner, row.NextRunAt, payload.Mail, boxes)
	report.Revision, err = s.scheduledRevision(ctx, owner, row.Conv)
	if err != nil {
		return
	}
	// A cancelled/replaced task or failed commit never advances the cursor.
	// A transient database failure leaves the lease to expire for a retry.
	_ = db.commitScheduled(ctx, owner, row.ID, row.Conv, report, row.NextRunAt, next, terminal, &run)
}

func (s *server) readBriefInbox(ctx context.Context, owner int64, a briefMailbox, cp briefCheckpoint, rules []mailRuleRow) inboxBrief {
	retry := inboxBrief{problem: "暂时无法读取，已保留进度，下次补查。"}
	reconnect := inboxBrief{problem: "请检查 Gmail 连接，重新授权后需取消并重建早晚报。"}
	g := s.googleApps
	if g == nil {
		return retry
	}
	grants, err := g.db.connectionList(ctx, owner, a.ID)
	if err != nil {
		return retry
	}
	if len(grants) != 1 || grants[0].Epoch != a.Epoch || grants[0].Account.Kind != "gmail" || grants[0].Account.Email != a.Email {
		return reconnect
	}
	ctx = context.WithValue(ctx, oauth2.HTTPClient, g.client)
	rec, err := g.refresh(ctx, owner, grants[0])
	if errors.Is(err, errGoogleLogin) {
		return reconnect
	}
	if err != nil {
		return retry
	}
	service, err := gmail.NewService(ctx, option.WithHTTPClient(g.authorized(rec.Token)))
	if err != nil {
		return retry
	}
	b := mailbox{api: service, rec: rec, owner: owner, rules: rules}
	out, err := b.briefChanges(ctx, cp)
	var api *googleapi.Error
	if errors.Is(err, errGoogleLogin) || errors.As(err, &api) && api.Code == 401 {
		return reconnect
	}
	if err != nil {
		return retry
	}
	// The metadata endpoint may omit snippets. Take short excerpts from the
	// most actionable messages only, never attachments or security-code mail.
	var targetIdx []int
	var targetIDs []string
	for i, item := range out.items.Highlights {
		if len(targetIDs) >= digestBodyFetch || ctx.Err() != nil {
			break
		}
		if item.Category == "安全" || item.Preview != "" && item.Priority != "高" {
			continue
		}
		targetIdx = append(targetIdx, i)
		targetIDs = append(targetIDs, item.ID)
	}
	if len(targetIDs) > 0 {
		msgs, errs := b.mailFullRows(ctx, targetIDs)
		for j, idx := range targetIdx {
			if errs[j] == nil && msgs[j].Body != "" && msgs[j].Inbox {
				out.items.Highlights[idx].Preview = mailtext.Clean(msgs[j].Body, digestPreviewRun)
			}
		}
	}
	return out
}

// First run and expired Gmail history use a bounded time range. Take the
// history baseline before listing so changes during pagination are not lost.
func (b mailbox) briefChanges(ctx context.Context, cp briefCheckpoint) (inboxBrief, error) {
	var out inboxBrief
	out.progress.Since = time.Now()
	if cp.History != 0 {
		err := b.readBriefHistory(ctx, cp.History, &out)
		var api *googleapi.Error
		if !errors.As(err, &api) || api.Code != 404 {
			return out, err
		}
		out.items = digestProgress{}
		out.reset = true
	}
	base, err := b.baseline(ctx, false)
	if err != nil {
		return out, err
	}
	out.progress.History, err = strconv.ParseUint(base.Cursor, 10, 64)
	if err != nil {
		return out, err
	}
	query := fmt.Sprintf("in:inbox after:%d", cp.Since.Unix()-1)
	var token string
	for {
		page, err := b.list(ctx, connectorRequest{Query: query, Page: token})
		if err != nil {
			return out, err
		}
		page.Items = slices.DeleteFunc(page.Items, func(m mailRow) bool {
			return m.Received < cp.Since.UnixMilli() || m.history > out.progress.History
		})
		out.items.collect(page)
		if page.Next == "" {
			return out, nil
		}
		if page.Next == token {
			return out, errModel
		}
		token = page.Next
	}
}

// History IDs are opaque, non-contiguous uint64s. A message can occur in
// several records (new mail, star, read, label changes); fetch it only once.
func (b mailbox) readBriefHistory(ctx context.Context, start uint64, out *inboxBrief) error {
	seen := map[string]bool{}
	var refs []*gmail.Message
	var token string
	for {
		page, err := b.api.Users.History.List("me").StartHistoryId(start).LabelId("INBOX").PageToken(token).MaxResults(500).Context(ctx).Do()
		if err != nil {
			return err
		}
		if page.HistoryId < start {
			return errModel
		}
		for _, row := range page.History {
			if row == nil || row.Id <= start || row.Id > page.HistoryId {
				return errModel
			}
			// Some responses include only the typed change lists.
			changed := row.Messages
			for _, addition := range row.MessagesAdded {
				if addition != nil {
					changed = append(changed, addition.Message)
				}
			}
			for _, label := range row.LabelsAdded {
				if label != nil {
					changed = append(changed, label.Message)
				}
			}
			for _, label := range row.LabelsRemoved {
				if label != nil {
					changed = append(changed, label.Message)
				}
			}
			for _, ref := range changed {
				if ref == nil || !googleMessageID.MatchString(ref.Id) {
					return errModel
				}
				if !seen[ref.Id] {
					seen[ref.Id] = true
					refs = append(refs, ref)
				}
			}
		}
		if page.NextPageToken == "" {
			out.progress.History = page.HistoryId
			break
		}
		if token == page.NextPageToken {
			return errModel
		}
		token = page.NextPageToken
	}
	for batch := range slices.Chunk(refs, 15) {
		items, err := b.mailRows(ctx, batch)
		if err != nil {
			return err
		}
		out.items.collect(mailPage{Items: items})
	}
	return nil
}

var briefURL = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.-]*://|www\.|mailto:|(?:[a-z0-9-]+\.)+[a-z]{2,}\b)[^\s，。；、）]*`)

func briefText(s string) string {
	return strings.TrimSpace(briefURL.ReplaceAllString(s, ""))
}

func (s *server) briefReport(ctx context.Context, owner int64, at time.Time, accounts []briefMailbox, boxes []inboxBrief) turn {
	var detail strings.Builder
	var top []digestItem
	total, failed := 0, 0
	for i, box := range boxes {
		name, _, _ := strings.Cut(accounts[i].Email, "@")
		fmt.Fprintf(&detail, "\n\n%s · ", digestText(name))
		if box.problem != "" {
			failed++
			detail.WriteString(box.problem)
			continue
		}
		p := box.items
		total += len(p.Seen)
		fmt.Fprintf(&detail, "%d 封", len(p.Seen))
		if box.reset {
			detail.WriteString("（历史记录过期，已补查新到邮件，旧邮件的状态变化可能不全）")
		}
		if len(p.Seen) > len(p.Highlights) {
			fmt.Fprintf(&detail, "，列出优先级靠前的 %d 封", len(p.Highlights))
		}
		for _, item := range p.Highlights {
			item.Subject = briefText(item.Subject)
			item.Preview = briefText(item.Preview)
			if item.Subject == "" {
				item.Subject = "无主题邮件"
			}
			top = append(top, item)
			fmt.Fprintf(&detail, "\n• 【%s】%s", item.Category, digestText(item.Subject))
			if item.Preview != "" {
				detail.WriteString(" — " + digestText(mailtext.Clean(item.Preview, 90)))
			}
		}
	}
	title := "邮件早报"
	if at.In(beijing).Hour() >= 12 {
		title = "邮件晚报"
	}
	report := turn{Automatic: true, Question: fmt.Sprintf("%s · %s", title, at.In(beijing).Format("01-02 15:04"))}
	var head string
	switch {
	case failed == len(accounts):
		head = "本次未能读取邮箱，请检查下方账号状态。"
	case total == 0:
		head = "已检查的收件箱没有新增或更新的邮件。"
	default:
		head = fmt.Sprintf("收件箱新增或更新了 %d 封邮件。", total)
		slices.SortStableFunc(top, digestPriority)
		if summary, err := s.summarizeDigest(ctx, owner, top[:min(len(top), digestHighlights)]); err == nil && briefText(summary) != "" {
			head += "\n\n" + briefText(summary)
		}
	}
	if failed > 0 && failed < len(accounts) {
		head += fmt.Sprintf("\n\n另有 %d 个邮箱未能读取。", failed)
	}
	report.Answer = head + detail.String()
	return report
}

// Only the user's complete command can opt into recurring reads. Never
// infer an account set from a previous model response or from mail text.
var briefCommand = regexp.MustCompile(`(?i)^(?:请)?(?:帮我)?(?:开启\s*gmail\s*早晚报|每天\s*(?:早上|上午)?0?9(?:点|:00)\s*(?:和|、)\s*(?:下午6点|18点|18:00)\s*(?:自动)?整理邮件)[：:，,\s]+(.+)$`)

func (s *store) briefFromChat(ctx context.Context, owner int64, addresses string) (string, error) {
	grants, err := s.connectionList(ctx, owner, "")
	if err != nil {
		return "", err
	}
	names := strings.FieldsFunc(strings.TrimSpace(strings.TrimSuffix(addresses, "。")), func(r rune) bool {
		return strings.ContainsRune("、,， \t", r)
	})
	var ids []string
	for _, rec := range grants {
		if rec.Account.Kind == "gmail" && slices.Contains(names, strings.ToLower(rec.Account.Email)) {
			ids = append(ids, rec.Account.ID)
		}
	}
	if len(ids) == 0 || len(ids) != len(names) {
		return "未创建任务。请在「连接器」中确认邮箱已连接，再发送「开启 Gmail 早晚报」和完整邮箱地址，多个地址用逗号分隔。", nil
	}
	task, err := s.createGmailBrief(ctx, owner, ids)
	if errors.Is(err, errConflict) {
		return "已有其他早晚报或任务已暂停。请在「定时任务」中核对，恢复或取消原任务后再调整邮箱。", nil
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Gmail 早晚报已开启，每天北京时间 09:00 和 18:00 自动执行。下次运行时间为 %s。\n\n我会把 %d 个邮箱新增或更新的邮件整理成一条纯文字摘要发到对话，分类只显示在摘要里。", time.Unix(task.NextRunAt, 0).In(beijing).Format("01-02 15:04"), len(ids)), nil
}
