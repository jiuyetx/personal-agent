package webchat

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

type interestPreview struct {
	Text    string               `json:"text"`
	Checked map[string]time.Time `json:"checked"`
	Failed  int                  `json:"failed"`
	Reasons map[string]int       `json:"reasons"`
}

func interestSelect(snap interestSnapshot, from, end time.Time, jobs bool) []interestItem {
	var candidates []interestItem
	for _, r := range snap.records {
		if _, ok := snap.checked[r.source]; !ok {
			continue
		}
		if (r.source == jobsSource) != jobs || !jobs && (r.at.Before(from) || !r.at.Before(end)) {
			continue
		}
		item, reason := classifyInterest(r, end)
		if reason != "" {
			snap.reasons[reason]++
			continue
		}
		candidates = append(candidates, item)
	}
	slices.SortStableFunc(candidates, interestCompare)
	seen := map[string]bool{}

	var selected []interestItem
	for _, item := range candidates {
		duplicate := false
		for _, key := range item.keys {
			if seen[key] {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		for _, key := range item.keys {
			seen[key] = true
		}
		selected = append(selected, item)
		if len(selected) >= 32 {
			break
		}
	}
	return selected
}

func interestCompare(a, b interestItem) int {
	if a.expires.IsZero() != b.expires.IsZero() {
		if !a.expires.IsZero() {
			return -1
		}
		return 1
	}
	if !a.expires.Equal(b.expires) && !a.expires.IsZero() {
		if a.expires.Before(b.expires) {
			return -1
		}
		return 1
	}
	if a.evidence != b.evidence {
		if a.evidence {
			return -1
		}
		return 1
	}
	if a.priority != b.priority {
		return b.priority - a.priority
	}
	if a.record.at.After(b.record.at) {
		return -1
	}
	if a.record.at.Before(b.record.at) {
		return 1
	}
	return strings.Compare(a.record.id, b.record.id)
}

func interestFormat(items []interestItem) string {
	if len(items) == 0 {
		return "本期没有达到条件的内容。"
	}
	var b strings.Builder
	for _, x := range items {
		if !interestSafeItem(x) {
			continue
		}
		fmt.Fprintf(&b, "【%s】%s\n%s。\n", x.topic, x.title, x.summary)
		if x.evidenceText != "" {
			fmt.Fprintf(&b, "依据：%s\n", x.evidenceText)
		}
		label := "文章发布时间（导出）"
		if x.record.source == jobsSource {
			label = "岗位更新时间（快照）"
		}
		fmt.Fprintf(&b, "%s（%s） %s\n\n", label, x.record.at.In(beijing).Format("2006-01-02"), x.record.link)
	}
	if b.Len() == 0 {
		return "本期没有达到条件的内容。"
	}
	return strings.TrimSpace(b.String())
}

func interestSafeItem(x interestItem) bool {
	return x.evidence && strings.TrimSpace(x.title) != "" && strings.TrimSpace(x.summary) != "" &&
		!unsafeInterest(x.title+" "+x.summary+" "+x.evidenceText+" "+x.record.link)
}

func (s *server) interestPreviewAPI(ctx context.Context, _ *store, owner int64, r *http.Request) (any, error) {
	g, err := s.interestAccess(owner)
	if err != nil {
		return nil, err
	}
	var body struct {
		Days        int  `json:"days"`
		Jobs        bool `json:"jobs"`
		IncludeJobs bool `json:"include_jobs"`
	}
	if !decodeBody(r, &body) || body.Days < 0 || body.Days > 7 || (body.Jobs || body.IncludeJobs) && !g.Jobs || body.Jobs && body.IncludeJobs || body.Days > 0 && (body.Jobs || body.IncludeJobs) {
		return nil, errInvalid
	}
	now := time.Now()
	from := now.Add(-24 * time.Hour)
	end := now
	if body.Days > 0 {
		today := now.In(beijing)
		end = time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, beijing).AddDate(0, 0, 1-body.Days)
		from = end.AddDate(0, 0, -1)
	}
	if body.Jobs {
		g.Sources = nil
	} else if !body.IncludeJobs {
		g.Jobs = false
	}
	snap := s.interest.snapshot(ctx, g, now, from)
	items := interestSelect(snap, from, end, body.Jobs)
	if body.IncludeJobs {
		items = append(items, interestSelect(snap, from, end, true)...)
		slices.SortStableFunc(items, interestCompare)
	}
	if g.Model && s.checkInterestGrant(owner, &g) == nil {
		var modelErr error
		items, modelErr = s.interestSummarize(ctx, owner, items)
		if modelErr != nil {
			snap.reasons["模型暂不可用，采用规则结果"]++
		}
	}
	verified := make([]interestItem, 0, 5)
	topics := map[string]int{}
	jobs := 0
	linkCtx, stopLinks := context.WithTimeout(ctx, 20*time.Second)
	linkCtx, closeLinkClient := withInterestLinkClient(linkCtx)
	for pos := 0; pos < len(items) && len(verified) < 5; {
		if linkCtx.Err() != nil {
			snap.reasons["链接验证超时"]++
			break
		}
		var wave []interestItem
		var waveLinks []string
		for pos < len(items) && len(wave) < interestLinkConcurrency {
			item := items[pos]
			pos++
			if !item.evidence {
				snap.reasons["缺乏可核实的中文摘要"]++
				continue
			}
			if topics[item.topic] >= 3 || body.IncludeJobs && item.record.source == jobsSource && jobs >= 2 {
				continue
			}
			wave = append(wave, item)
			waveLinks = append(waveLinks, item.record.link)
		}
		if len(wave) == 0 {
			break
		}
		checks := checkInterestLinksBatch(linkCtx, waveLinks, s.interest.linkOK)
		timedOut := false
		for i, item := range wave {
			if len(verified) == 5 {
				break
			}
			if topics[item.topic] >= 3 || body.IncludeJobs && item.record.source == jobsSource && jobs >= 2 {
				continue
			}
			if checks[i] {
				verified = append(verified, item)
				topics[item.topic]++
				if item.record.source == jobsSource {
					jobs++
				}
			} else if linkCtx.Err() != nil {
				snap.reasons["链接验证超时"]++
				timedOut = true
				break
			} else {
				snap.reasons["链接未验证"]++
			}
		}
		if timedOut {
			break
		}
	}
	closeLinkClient()
	stopLinks()
	items = interestLimit(verified, body.IncludeJobs)
	text := interestFormat(items)
	if len(snap.checked) == 0 && snap.failed > 0 {
		text = "数据源暂时无法读取，请稍后重试。"
	}
	// Source identities are hashes, and no filesystem paths reach the caller.
	return interestPreview{text, snap.checked, snap.failed, snap.reasons}, nil
}

// Limit only after checking evidence and links, so rejected candidates do not
// occupy a place. On first preview reserve at most two places for existing jobs.
func interestLimit(items []interestItem, mixed bool) []interestItem {
	counts := map[string]int{}
	seen := map[string]bool{}
	var out []interestItem
	for _, x := range items {
		if counts[x.topic] >= 3 || mixed && x.record.source == jobsSource && counts["initial_jobs"] >= 2 {
			continue
		}
		duplicate := false
		for _, k := range x.keys {
			if seen[k] {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		for _, k := range x.keys {
			seen[k] = true
		}
		counts[x.topic]++
		if x.record.source == jobsSource {
			counts["initial_jobs"]++
		}
		out = append(out, x)
		if len(out) == 5 {
			break
		}
	}
	return out
}
