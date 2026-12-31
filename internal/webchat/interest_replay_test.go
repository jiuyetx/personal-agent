package webchat

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A manually staged, read-only snapshot. Never enabled by go test by default.
// The source grant and snapshot are local test inputs, not server settings.
func TestInterestReplay(t *testing.T) {
	dir := os.Getenv("INTEREST_REPLAY_DIR")
	if dir == "" {
		t.Skip("no staged snapshot")
	}
	data, err := os.ReadFile(filepath.Join(dir, "grant.json"))
	if err != nil {
		t.Fatal(err)
	}
	var grant interestGrant
	if err = json.Unmarshal(data, &grant); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if raw := os.Getenv("INTEREST_REPLAY_AT"); raw != "" {
		now, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			t.Fatal("invalid replay time")
		}
	}
	r := &interestReader{read: func(j bool, id string, max int64) ([]byte, error) {
		name := "list.json"
		if j {
			name = "jobs.json"
		} else if id != "" {
			if !interestID.MatchString(id) {
				return nil, errInterest
			}
			name = id + ".json"
		}
		return boundedInterestFile(dir, name, max)
	}, check: func(context.Context, bool) (time.Time, error) { return now, nil }}
	snap := r.snapshot(context.Background(), grant, now, now.AddDate(0, 0, -8))
	rawIndex, _ := os.ReadFile(filepath.Join(dir, "list.json"))
	var index [][]json.RawMessage
	_ = json.Unmarshal(rawIndex, &index)
	allowed := map[string]bool{}
	for _, src := range grant.Sources {
		allowed[src.key()] = true
	}

	localModel := &server{model: ollama{client(45 * time.Second), os.Getenv("INTEREST_REPLAY_MODEL"), "http://127.0.0.1:11434"}}
	for days := 0; days <= 7; days++ {
		end := now
		start := end.Add(-24 * time.Hour)
		if days > 0 {
			local := now.In(beijing)
			end = time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, beijing).AddDate(0, 0, 1-days)
			start = end.AddDate(0, 0, -1)
		}
		indexed, details, hard, topic, facts := 0, 0, 0, 0, 0
		for _, row := range index {
			if len(row) != 5 {
				continue
			}
			var category, feed, date, title string
			_ = json.Unmarshal(row[1], &category)
			_ = json.Unmarshal(row[2], &feed)
			_ = json.Unmarshal(row[3], &date)
			_ = json.Unmarshal(row[4], &title)
			at, e := time.ParseInLocation("2006-01-02 15:04", date, beijing)
			if e != nil || at.Before(start) || !at.Before(end) || !allowed[interestKey(category, feed)] {
				continue
			}
			indexed++
			if unsafeInterest(title) {
				hard++
				continue
			}
			if _, e = os.Stat(filepath.Join(dir, string(row[0])+".json")); e == nil {
				details++
			}
		}
		for _, rec := range snap.records {
			if rec.source == jobsSource || rec.at.Before(start) || !rec.at.Before(end) {
				continue
			}
			item, reason := classifyInterest(rec, end)
			if reason == "主旨或旧文过滤" || reason == "旧文链接" {
				hard++
			}
			if reason == "" {
				topic++
				if item.evidence {
					facts++
				}
			}
		}
		items := interestSelect(snap, start, end, false)
		dedup := len(items)
		modelEvidence := 0
		if localModel.model.model != "" && grant.Model {
			var modelErr error
			items, modelErr = localModel.interestSummarize(context.Background(), 1, items)
			if modelErr != nil {
				snap.reasons["模型暂不可用，采用规则结果"]++
			}
			for _, item := range items {
				if item.evidence {
					modelEvidence++
				}
			}
		}
		var verified []interestItem
		for _, item := range items {
			if item.evidence && interestPublicLink(context.Background(), item.record.link) {
				verified = append(verified, item)
			}
		}
		modelState := "未启用，仅规则降级"
		if localModel.model.model != "" && grant.Model {
			modelState = "本机模型，证据仍需规则核验"
		}
		fmt.Printf("\n文章 %s - %s\n索引窗口=%d 已读正文=%d 硬过滤=%d 主题候选=%d 去重后=%d 规则事实=%d 模型后事实=%d 链接通过=%d 最终=%d 模型=%s\n%s\n", start.Format(time.RFC3339), end.Format(time.RFC3339), indexed, details, hard, topic, dedup, facts, modelEvidence, len(verified), len(interestLimit(verified, false)), modelState, interestFormat(interestLimit(verified, false)))
	}
	first := interestSelect(snap, now.Add(-24*time.Hour), now, false)
	first = append(first, interestSelect(snap, time.Time{}, now, true)...)
	var combined []interestItem
	for _, item := range first {
		if item.evidence && interestPublicLink(context.Background(), item.record.link) {
			combined = append(combined, item)
		}
	}
	fmt.Printf("\n首次合并预览\n%s\n", interestFormat(interestLimit(combined, true)))
	var jobs []interestItem
	for _, item := range interestSelect(snap, time.Time{}, now, true) {
		if item.evidence && interestPublicLink(context.Background(), item.record.link) {
			jobs = append(jobs, item)
		}
	}
	fmt.Printf("\n当前岗位\n%s\n失败来源数 %d，过滤计数 %v\n", interestFormat(interestLimit(jobs, false)), snap.failed, snap.reasons)
}
