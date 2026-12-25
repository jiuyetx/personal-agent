package wechat

import (
	"context"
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

func TestCoachExecutionPostgres(t *testing.T) {
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	at := analyticsDay(16, 10)
	b := fixture(t)
	b.app.Session.ID, b.Project, b.qualityEnabled = "w11-execution", "go", true
	b.LearningPollAt = at
	b.app.Index.File = filepath.Join(t.TempDir(), "index.jsonl")
	content := []byte("{}\n")
	wm, err := json.Marshal(dataops.IndexWatermark{Refreshed: at, SHA256: fmt.Sprintf("%x", sha256.Sum256(content))})
	if err != nil {
		t.Fatal(err)
	}
	for suffix, data := range map[string][]byte{"": content, ".watermark.json": wm} {
		if err := os.WriteFile(b.app.Index.File+suffix, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	send := w11Send(t, &b)
	baseline := w11Ticket(t, send("/quiz go", at))
	w11Expect(t, send("/answer "+baseline+" A", at), "未通过")
	w11Expect(t, send("/coach 45", at), "/coach choose", "共 45 分钟")
	id := b.CoachProposals[b.Project].Options[0].ID
	if len(b.Plans) != 0 || len(b.Tasks) != 0 || len(b.Retests) != 0 {
		t.Fatal("proposal executed before selection or approval")
	}
	w11Expect(t, send("/coach choose "+id+" b 20:00", at), planner.Draft)
	w11Expect(t, send("/coach choose "+id+" a", at), "优先核对测验")
	if len(b.Plans) != 1 || len(b.Tasks) != 0 || len(b.Retests) != 0 || b.Plans[0].Archive != "" {
		t.Fatal("selected draft already has side effects")
	}
	scope := learning.Scope{Owner: b.app.Session.ID, Project: b.Project}
	before, err := db.LearningQuality(t.Context(), scope, at)
	if err != nil || len(before.Events) != 0 {
		t.Fatal(len(before.Events), err)
	}
	w11Expect(t, send("/done "+id+" 1", at), "核对已确认计划")
	w11Expect(t, send("/approve "+id+" both", at), "已确认")
	w11Expect(t, send("/approve "+id+" both", at), "已确认")
	after, err := db.LearningQuality(t.Context(), scope, at)
	if err != nil || len(after.Events) != 3 || len(b.Tasks) != 1 || b.Plans[0].Archive != planner.Waiting {
		t.Fatal(len(after.Events), len(b.Tasks), err)
	}
	doc, ready := b.nextArchive(at)
	if !ready || doc.ID != id {
		t.Fatal("approved draft did not reach the archive queue")
	}
	vault := t.TempDir()
	if err := planner.Save(vault, doc); err != nil {
		t.Fatal(err)
	}
	b.completeArchive(receipt{id: id}, at)
	note, err := os.ReadFile(filepath.Join(vault, planner.Folder, doc.Filename()))
	if err != nil || !strings.Contains(string(note), "优先核对测验") || b.Plans[0].Archive != planner.Filed {
		t.Fatal("archive was not completed", err)
	}
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	w11Expect(t, send("/done "+id+" 1", at), "已登记复测", "2030-04-23")
	send("/undo "+id+" 1", at.Add(time.Minute))
	if len(b.Retests) != 0 {
		t.Fatal("undo left an unissued retest")
	}
	w11Expect(t, send("/done "+id+" 1", at.Add(2*time.Minute)), "已登记复测")
	send("/done "+id+" 1", at.Add(3*time.Minute))
	if len(b.Retests) != 1 {
		t.Fatal("completion added duplicate retests")
	}
	beforeReminder := len(b.Pending)
	if !b.due(at.Add(10*time.Hour)) || b.due(at.Add(10*time.Hour)) || len(b.Pending) != beforeReminder+1 {
		t.Fatal("plan reminder did not fire exactly once")
	}
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	w11Expect(t, send("/retest "+id, at.AddDate(0, 0, 5)), "2030-04-22 开放")
	day7 := at.AddDate(0, 0, 7)
	restarted := fixture(t)
	restarted.app.Session.ID, restarted.app.Index.File, restarted.qualityEnabled = scope.Owner, b.app.Index.File, true
	if err := restarted.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	b = restarted
	if reminder := b.retestReminder(day7); !strings.Contains(reminder, id) {
		t.Fatal(reminder)
	}
	first := send("/retest "+id, day7)
	w11Expect(t, first, "同考点换题复测")
	followup := w11Ticket(t, first)
	if again := w11Ticket(t, send("/retest "+id, day7)); again != followup || again == baseline {
		t.Fatal(again, followup, baseline)
	}
	old, err := db.QuizRecord(t.Context(), scope, baseline)
	if err != nil {
		t.Fatal(err)
	}
	next, err := db.QuizRecord(t.Context(), scope, followup)
	if err != nil || old.Spec.Key == next.Spec.Key || old.Spec.Topic != next.Spec.Topic {
		t.Fatal(old.Spec.Key, next.Spec.Key, err)
	}
	w11Expect(t, send("/answer "+followup+" A", day7), "结果 通过")
	w11Expect(t, send("/retest", day7), "完整窗口应测 0")
	day9 := at.AddDate(0, 0, 9)
	b.Retests["123456789abc"] = retestCycle{Project: "go", Baseline: baseline, Practiced: at}
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	w11Expect(t, send("/retest", day9), "完整窗口应测 2 项，已有效复测 1 项", "覆盖率 1/2（50.0%）", "通过率 1/1（100.0%）", "未通过→通过 1 项")
	send("/project other", day9)
	w11Expect(t, send("/retest "+id, day9), "当前项目没有该复测")
}

func TestMistakeReviewPostgres(t *testing.T) {
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	b := fixture(t)
	b.app.Session.ID, b.Project = "w11-mistake", "go"
	if err := b.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	at := analyticsDay(16, 10)
	send := w11Send(t, &b)
	w11Expect(t, send(`/mistake draft {"topic":"go","question":"OCR typo","answer":"A"}`, at), "待校对")
	id := b.MistakeDrafts["go"].ID
	scope := learning.Scope{Owner: b.app.Session.ID, Project: b.Project}
	assertRecord := func(want bool) {
		t.Helper()
		_, err := db.ApplyWechatMistake(t.Context(), scope.Owner, fmt.Sprintf("inspection-%t", want), func(ctx context.Context, raw []byte, repo postgres.MistakeRepository) ([]byte, error) {
			saved, found, err := repo.Find(ctx, scope, id)
			if err != nil {
				return nil, err
			}
			if found != want || found && (saved.Question != "Corrected question" || saved.Revision != 2) {
				return nil, fmt.Errorf("unexpected saved revision")
			}
			return raw, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	assertRecord(false)
	w11Expect(t, send(`/mistake edit `+id+` 1 {"topic":"go","question":"Corrected question","answer":"A"}`, at), "版本 2")
	w11Expect(t, send("/mistake approve "+id+" 1", at), "版本已变更")
	queued := b.Pending[len(b.Pending)-1]
	send("/project other", at)
	b.checkReview(&queued, at)
	if queued.Text != staleReview {
		t.Fatal("screenshot preview survived a project change")
	}
	w11Expect(t, send("/mistake approve "+id+" 2", at), "当前项目没有")
	send("/project go", at)
	w11Expect(t, send("/mistake approve "+id+" 2", at), "已入库")
	w11Expect(t, send("/mistake approve "+id+" 2", at), "已入库")
	assertRecord(true)
}

func w11Send(t *testing.T, b **bot) func(string, time.Time) string {
	t.Helper()
	var serial int
	return func(line string, at time.Time) string {
		t.Helper()
		serial++
		msg := inbound(t)
		msg.ID = json.RawMessage(fmt.Sprint(serial))
		msg.Items[0].Text.Text = line
		before := len((*b).Pending)
		if err := (*b).acceptAt(t.Context(), msg, at); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		for _, p := range (*b).Pending[before:] {
			out.WriteString(p.Text)
		}
		return out.String()
	}
}

func w11Expect(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Fatalf("expected %q in %q", want, text)
		}
	}
}

func w11Ticket(t *testing.T, reply string) string {
	t.Helper()
	match := ticketID.FindStringSubmatch(reply)
	if len(match) != 2 {
		t.Fatal(reply)
	}
	return match[1]
}
