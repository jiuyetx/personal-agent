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
	"personal-agent/internal/quiz"
)

func TestDiagnosisPostgres(t *testing.T) {
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	at := analyticsDay(20, 18)
	b := fixture(t)
	b.app.Session.ID, b.Project, b.qualityEnabled = "w10-diagnosis", "go", true
	b.LearningPollAt = at
	b.app.Index.File = filepath.Join(t.TempDir(), "index.jsonl")
	index := []byte(`{"id":"example","title":"Example","path":"example.md","text":"Example","project":"go"}`)
	if err := os.WriteFile(b.app.Index.File, index, 0600); err != nil {
		t.Fatal(err)
	}
	watermark, err := json.Marshal(dataops.IndexWatermark{Refreshed: at.Add(-time.Hour), SHA256: fmt.Sprintf("%x", sha256.Sum256(index))})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b.app.Index.File+".watermark.json", watermark, 0600); err != nil {
		t.Fatal(err)
	}

	cohorts := []struct {
		day, total, completed int
		topic                 string
	}{
		{9, 5, 4, "go"}, {10, 5, 5, "java"}, {16, 6, 3, "go"}, {17, 4, 4, "java"},
	}
	for _, c := range cohorts {
		p := studyPlan("go", analyticsDay(c.day, 9), c.total)
		p.Topic = c.topic
		b.Plans = append(b.Plans, p)
	}
	if err := b.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	var serial int
	send := func(line string, stamp time.Time) string {
		t.Helper()
		serial++
		m := inbound(t)
		m.ID = json.RawMessage(fmt.Sprint(serial))
		m.Items[0].Text.Text = line
		before := len(b.Pending)
		if err := b.acceptAt(t.Context(), m, stamp); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		for _, d := range b.Pending[before:] {
			out.WriteString(d.Text)
		}
		return out.String()
	}
	expect := func(text string, parts ...string) {
		t.Helper()
		for _, p := range parts {
			if !strings.Contains(text, p) {
				t.Fatalf("missing %q in %q", p, text)
			}
		}
	}
	issue := func(topic string, stamp time.Time) string {
		t.Helper()
		response := send("/quiz "+topic, stamp)
		match := ticketID.FindStringSubmatch(response)
		if len(match) != 2 {
			t.Fatal(response)
		}
		return match[1]
	}
	earliest := b.Plans[0].ID
	for i, c := range cohorts {
		stamp := analyticsDay(c.day, 10)
		p := b.Plans[i]
		expect(send("/approve "+p.ID+" track", stamp), "已确认")
		for step := 1; step <= c.completed; step++ {
			expect(send(fmt.Sprintf("/done %s %d", p.ID, step), stamp.Add(time.Hour)), "已完成")
		}
	}

	old := at.Add(-31 * 24 * time.Hour)
	oldID := issue("rag", old)
	expect(send("/answer "+oldID+" A", old), "未通过")
	failed := issue("go", at.Add(-4*time.Hour))
	expect(send("/answer "+failed+" A", at.Add(-4*time.Hour)), "未通过")
	pending := issue("go", at.Add(-3*time.Hour))
	expect(send("/answer "+pending+" 需要 context.WithTimeout", at.Add(-3*time.Hour)), "待人工复核")
	reply := send("/coach 45", at)
	expect(reply, "9/10（90.00%）", "7/10（70.00%）", "变化 -20.00", "组内 -15.00", "结构 -5.00",
		earliest+" 第 5 项", failed, "闭卷重答", "待核实")
	if strings.Count(reply, "共 45 分钟") != 2 || strings.Contains(reply, oldID) {
		t.Fatal(reply)
	}
	for _, p := range b.Plans {
		if p.Status != planner.Approved {
			t.Fatal("coach created or modified a plan")
		}
	}
	expect(send("/learn ask 本周完成率", at), "7/10（70.0%）")

	passed := issue("go", at.Add(-2*time.Hour))
	expect(send("/answer "+passed+" B", at.Add(-2*time.Hour)), "结果 通过")
	reply = send("/coach 45", at)
	expect(reply, pending, "待复核")
	if strings.Contains(reply, failed) || strings.Contains(reply, "闭卷重答") {
		t.Fatal(reply)
	}
	expect(send("/quiz correct "+pending+" pass 已人工核验", at.Add(time.Minute)), "通过")
	scope := learning.Scope{Owner: b.app.Session.ID, Project: b.Project}
	got, err := db.RecentStudyAttempts(t.Context(), scope, at)
	if err != nil || len(got) != 2 || got[1].ID != pending || got[1].Decision != quiz.Pending {
		t.Fatal(got, err)
	}
	expect(send("/coach 45", at.Add(2*time.Minute)), passed, "优先做诊断练习")

	expect(send("/carry", at), "学习任务顺延")
	carried := b.Plans[len(b.Plans)-1].ID
	expect(send("/approve "+carried+" track", at), "已确认")
	reply = send("/coach 45", at)
	expect(reply, "组内 -15.00", "结构 -5.00", carried)
	if strings.Contains(reply, earliest) {
		t.Fatal(reply)
	}
	d := b.Pending[len(b.Pending)-1]
	if d.Review == nil || !d.Review.Evaluation {
		t.Fatal("missing diagnosis guard")
	}
	send("/project isolated", at)
	if b.Project != "isolated" {
		t.Fatal("project switch failed")
	}
	b.checkReview(&d, at)
	if d.Text != staleReview {
		t.Fatal("diagnosis crossed project switch")
	}
	reply = send("/coach 45", at)
	expect(reply, "无到期样本", "暂无可用答卷", "当前项目没有已确认的待办")
	if strings.Contains(reply, pending) || strings.Contains(reply, carried) {
		t.Fatal(reply)
	}
	b.LearningPollAt = at.Add(-15 * time.Minute)
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	expect(send("/coach 45", at), "暂停综合学习评价")
}
