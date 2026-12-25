package wechat

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/dataops"
	"personal-agent/internal/learning"
	"personal-agent/internal/planner"
	"personal-agent/internal/postgres"
)

func TestDataOpsPostgres(t *testing.T) {
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	b := fixture(t)
	b.qualityEnabled = true
	b.Project, b.app.Session.ID = "go", "dataops-integration"
	now := time.Now().In(china).Truncate(time.Second)
	b.LearningPollAt = now
	b.app.Index.File = filepath.Join(t.TempDir(), "index.jsonl")
	content := []byte(`{"id":"example","title":"学习例子","project":"go","text":"复习","path":"example.md"}`)
	if err := os.WriteFile(b.app.Index.File, content, 0600); err != nil {
		t.Fatal(err)
	}
	fresh := func(at time.Time, digest string) {
		t.Helper()
		raw, err := json.Marshal(dataops.IndexWatermark{Refreshed: at, SHA256: digest})
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(b.app.Index.File+".watermark.json", raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(content))
	fresh(now.Add(-time.Hour), hash)
	p := studyPlan("go", now.Add(-2*time.Hour), 4)
	p.Date = now.AddDate(0, 0, -3).Format(time.DateOnly)
	b.Plans = []planner.Run{p}
	if err := b.startLearning(ctx, db); err != nil {
		t.Fatal(err)
	}
	id := 0
	sendAt := func(key int, line string, at, source time.Time) string {
		t.Helper()
		m := inbound(t)
		m.ID = json.RawMessage(fmt.Sprint(key))
		m.Items[0].Text.Text = line
		if !source.IsZero() {
			m.CreatedMS = source.UnixMilli()
		}
		prev := len(b.Pending)
		if err := b.acceptAt(ctx, m, at); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		for _, d := range b.Pending[prev:] {
			out.WriteString(d.Text)
		}
		return out.String()
	}
	send := func(line string) string {
		t.Helper()
		id++
		return sendAt(id, line, time.Now().Add(time.Second), time.Time{})
	}
	expect := func(reply string, values ...string) {
		t.Helper()
		for _, v := range values {
			if !strings.Contains(reply, v) {
				t.Fatalf("missing %q in %q", v, reply)
			}
		}
	}
	id++
	approvalID := id
	expect(sendAt(id, "/approve "+p.ID+" track", now.Add(-time.Hour), time.Time{}), "已确认")
	expect(send("/dataops"), "4 项任务", "重算 #1")
	expect(send("/dataops on"), "已开启")
	sweep := func() int {
		t.Helper()
		old := len(b.Pending)
		if _, err := b.scanDataOps(ctx, b.DataOps.Project, time.Now().Add(time.Second), true); err != nil {
			t.Fatal(err)
		}
		if err := b.save(); err != nil {
			t.Fatal(err)
		}
		return len(b.Pending) - old
	}
	if sweep() != 1 || sweep() != 0 {
		t.Fatal("backlog alert repeated")
	}

	// Restore the same persisted monitor, including its notification knowledge.
	next := fixture(t)
	next.qualityEnabled = true
	next.app.Session.ID, next.app.Index.File = b.app.Session.ID, b.app.Index.File
	if err := next.startLearning(ctx, db); err != nil {
		t.Fatal(err)
	}
	b = next
	if sweep() != 0 {
		t.Fatal("backlog repeated after restart")
	}

	// Simulate a checkpoint that contains a completion which has not arrived in the log.
	applied := now.Add(-30 * time.Minute)
	b.Plans[0].Completed = map[int]time.Time{1: applied}
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	expect(send("/dataops"), "未对齐", "暂停")
	expect(send("/learn week"), "暂停评价")
	expect(send("/coach 45"), "暂停综合学习评价")
	expect(send("/review-day"), "暂停综合学习评价")
	if status := send("/dataops"); strings.Contains(status, "超过当前截止时间") {
		t.Fatal(status)
	}
	if sweep() != 1 || sweep() != 0 {
		t.Fatal("missing-data alert repeated")
	}

	// Backfill the earlier occurrence. The original deadline still anchors reporting.
	ref := learning.StepRef{PlanID: p.ID, Step: 1}
	_, err = db.ApplyWechatLearning(ctx, b.app.Session.ID, "fixture-backfill", now, func(raw []byte) ([]byte, []learning.Event, error) {
		return raw, []learning.Event{{
			Scope: learning.Scope{Project: "go"}, Kind: learning.Completed, Root: ref, Step: ref,
			OccurredAt: applied, RecordedAt: now,
		}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if duplicate := sendAt(approvalID, "/approve "+p.ID+" track", now, time.Time{}); duplicate != "" {
		t.Fatal("duplicate command executed")
	}
	expect(send("/dataops"), "1 条事件迟到且已入库", "1 个学习消息编号重复投递", "3 项任务", "重算 #2")
	expect(send("/dataops"), "重算 #2")
	expect(send("/learn week"), "学习周报")
	if sweep() != 1 || sweep() != 0 {
		t.Fatal("recovery issues repeated")
	}
	// Capture wire-level lateness without backdating the state transition.
	id++
	expect(sendAt(id, "/done "+p.ID+" 2", now, now.Add(-45*time.Minute)), "已完成")
	expect(send("/dataops"), "2 条事件迟到且已入库", "重算 #3")

	fresh(now.Add(-48*time.Hour), hash)
	expect(send("/dataops"), "超过 36 小时未刷新", "暂停")
	expect(send("/learn week"), "学习周报")
	expect(send("/coach 45"), "暂停综合学习评价")
	fresh(now, strings.Repeat("a", 64))
	expect(send("/dataops"), "还未同步到刷新水位", "暂停")
	d := delivery{Text: "先前排队的复习建议", Review: &reviewCitationGuard{Project: "go", Evaluation: true}}
	b.checkReview(&d, now)
	expect(d.Text, "暂停综合学习评价")
	expect(send("/dataops off"), "已关闭")
	before := len(b.Pending)
	fresh(now, hash)
	if !b.sweepDataOps(ctx, now.Add(time.Minute)) || b.DataOps.Checks["go"].Generation != 4 || len(b.Pending) != before {
		t.Fatal("automatic recovery must recalculate without an alert after opting out")
	}
	expect(send("/dataops"), "重算 #4")
	expect(send("/dataops"), "重算 #4")
}
