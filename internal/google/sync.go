package google

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	gmail "google.golang.org/api/gmail/v1"
	"google.golang.org/api/googleapi"
)

type checkpoint struct {
	Enabled bool
	History uint64
	Seen    []string
}

func (r *run) baseline() error {
	profile, e := r.gmail.Users.GetProfile("me").Context(r.ctx).Do()
	if e != nil || profile.HistoryId == 0 || !strings.EqualFold(profile.EmailAddress, r.config.Email) {
		return unavailable
	}
	r.Sync = checkpoint{Enabled: true, History: profile.HistoryId}
	return r.save()
}
func (r *run) poll() (string, error) {
	if !r.Sync.Enabled || !r.has(gmail.GmailReadonlyScope) {
		return "", nil
	}
	var page string
	var notices []string
	var ordinary int
	seen := append([]string(nil), r.Sync.Seen...)
	history := r.Sync.History
	for {
		h, e := r.gmail.Users.History.List("me").StartHistoryId(r.Sync.History).HistoryTypes("messageAdded").PageToken(page).MaxResults(50).Context(r.ctx).Do()
		var api *googleapi.Error
		if errors.As(e, &api) && api.Code == 404 {
			if err := r.baseline(); err != nil {
				return "", err
			}
			return "Gmail 同步游标已失效，已重设为当前时间。请用 /gmail search newer_than:7d 核对期间邮件。", nil
		}
		if e != nil || h.HistoryId < history {
			return "", unavailable
		}
		for _, row := range h.History {
			for _, entry := range row.MessagesAdded {
				if entry.Message == nil || slices.Contains(seen, entry.Message.Id) {
					continue
				}
				m, e := r.message(entry.Message.Id, false)
				if e == missingMail {
					continue
				}
				if e != nil {
					return "", e
				}
				seen = append(seen, m.Id)
				if !slices.Contains(m.LabelIds, "INBOX") || slices.Contains(m.LabelIds, "CATEGORY_PROMOTIONS") {
					continue
				}
				subject := strings.ToLower(header(m, "Subject"))
				if strings.Contains(subject, "面试") || strings.Contains(subject, "interview") {
					notices = append(notices, describe(m)+"\n核对后可用 /gmail interview "+m.Id+" 日期 15:00 60")
				} else if slices.Contains(m.LabelIds, "IMPORTANT") {
					notices = append(notices, describe(m))
				} else {
					ordinary++
				}
			}
			history = row.Id
			if len(seen)-len(r.Sync.Seen) >= 30 {
				break
			}
		}
		if len(seen)-len(r.Sync.Seen) >= 30 {
			break
		}
		page = h.NextPageToken
		if page == "" {
			history = h.HistoryId
			break
		}
	}
	if history != r.Sync.History {
		r.Sync.History = history
		r.Sync.Seen = seen[max(0, len(seen)-256):]
		if e := r.save(); e != nil {
			return "", e
		}
	}
	if len(notices) == 0 {
		return "", nil
	}
	return fmt.Sprintf("Gmail 新增 %d 封重点邮件，普通 %d 封。以下为未验证的邮件头。\n%s", len(notices), ordinary, strings.Join(notices[:min(5, len(notices))], "\n")), nil
}
