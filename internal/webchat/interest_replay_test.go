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
	localModel := &server{model: ollama{client(45 * time.Second), os.Getenv("INTEREST_REPLAY_MODEL"), "http://127.0.0.1:11434"}}
	for days := 0; days <= 7; days++ {
		end := now
		start := end.Add(-24 * time.Hour)
		if days > 0 {
			local := now.In(beijing)
			end = time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, beijing).AddDate(0, 0, 1-days)
			start = end.AddDate(0, 0, -1)
		}
		items := interestSelect(snap, start, end, false)
		if localModel.model.model != "" {
			var modelErr error
			items, modelErr = localModel.interestSummarize(context.Background(), 1, items)
			if modelErr != nil {
				snap.reasons["模型暂不可用，采用规则结果"]++
			}
		}
		var verified []interestItem
		for _, item := range items {
			if item.evidence && interestPublicLink(context.Background(), item.record.link) {
				verified = append(verified, item)
			}
		}
		fmt.Printf("\n文章 %s - %s\n%s\n", start.Format(time.RFC3339), end.Format(time.RFC3339), interestFormat(interestLimit(verified, false)))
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
