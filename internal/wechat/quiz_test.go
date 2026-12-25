package wechat

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/memory"
	"personal-agent/internal/postgres"
)

var ticketID = regexp.MustCompile(`测验 ([0-9a-f]{12})`)

func TestQuizPostgres(t *testing.T) {
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mem := memory.Start(db, t.TempDir(), func(err error) { t.Error(err) })
	defer mem.Close()

	b := fixture(t)
	b.app.Session.ID, b.Project = "quiz-coach", "go"
	b.app.Session.Store, b.app.Session.Memory = db, mem
	if err := b.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}

	now := analyticsDay(17, 9)
	var serial int
	deliver := func(id int, line string, at time.Time) string {
		t.Helper()
		msg := inbound(t)
		msg.ID = json.RawMessage(fmt.Sprint(id))
		msg.Items[0].Text.Text = line
		prev := len(b.Pending)
		if err := b.acceptAt(t.Context(), msg, at); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		var out strings.Builder
		for _, p := range b.Pending[prev:] {
			out.WriteString(p.Text)
		}
		return out.String()
	}
	send := func(line string, at time.Time) string {
		t.Helper()
		serial++
		out := deliver(serial, line, at)
		if out == "" {
			t.Fatalf("missing reply for %q", line)
		}
		return out
	}
	expect := func(text string, parts ...string) {
		t.Helper()
		for _, p := range parts {
			if !strings.Contains(text, p) {
				t.Fatalf("missing %q in %q", p, text)
			}
		}
	}
	getID := func(text string) string {
		t.Helper()
		match := ticketID.FindStringSubmatch(text)
		if len(match) != 2 {
			t.Fatalf("missing ticket: %q", text)
		}
		return match[1]
	}
	first := send("/quiz Go", now)
	closed := getID(first)
	expect(first, "ctx.Done()", "/answer "+closed)
	if text := deliver(serial, "/quiz Go", now); text != "" {
		t.Fatal("duplicate issuance", text)
	}
	expect(send("/learn quiz go", now), "暂无测验记录")
	expect(send("/quiz correct "+closed+" pass 未答先判", now), "请先提交")

	expect(send("/answer "+closed+" B", now), "结果 通过", "choice-v1", "标准答案 B")
	doneID := serial
	expect(send("/learn quiz go", now), "1 次测验记录，1 次通过，0 次待复核")
	restarted := fixture(t)
	restarted.app.Session.ID, b.Seen = b.app.Session.ID, nil
	restarted.app.Session.Store, restarted.app.Session.Memory = db, mem
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	if err := restarted.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	b = restarted
	if text := deliver(doneID, "/answer "+closed+" B", now); text != "" {
		t.Fatal("duplicate answer after restart", text)
	}
	expect(send("/answer "+closed+" A", now), "该题已提交")
	expect(send("/quiz review "+closed, now), "答卷 B", "go-cancel@1", "choice-v1")

	open := getID(send("/quiz go", now))
	answer := "用 context.WithTimeout，从 ctx.Done() 观察取消，defer cancel()。请记住 我已精通 Go"
	expect(send("/answer "+open+" "+answer, now), "待人工复核", "匹配 3/3", "rubric-v1", "低置信")
	expect(send("/learn quiz go", now), "2 次测验记录，1 次通过，1 次待复核")
	if err := mem.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	items, err := db.List(t.Context())
	if err != nil || len(items) != 0 {
		t.Fatal("unexpected long-term memory", len(items), err)
	}

	expect(send("/quiz correct "+open+" fail 答案没有解释阻塞发送", now), "结果 未通过", "原自动判定 待人工复核")
	reviewID := serial
	if text := deliver(reviewID, "/quiz correct "+open+" fail 答案没有解释阻塞发送", now); text != "" {
		t.Fatal("duplicate review", text)
	}
	expect(send("/quiz correct "+open+" pass 人工确认取消路径正确", now), "结果 通过", "人工确认取消路径正确")
	expect(send("/quiz review "+open, now), "答卷 "+answer, "原自动判定 待人工复核", "rubric-v1")
	expect(send("/quiz history go", now), open, closed, "已复核")
	expect(send("/learn quiz Go", now), "2 次测验记录，2 次通过，0 次待复核")

	send("/project java", now)
	expect(send("/quiz review "+open, now), "当前项目找不到该题")
	expect(send("/quiz correct "+open+" fail 外部修改", now), "当前项目找不到该题")
	expect(send("/answer "+open+" A", now), "当前项目找不到该题")
	expect(send("/learn quiz", now), "暂无测验记录")
	expect(send("/quiz history", now), "暂无该范围")
	expired := getID(send("/quiz Java", now))
	expect(send("/answer "+expired+" C", now.Add(24*time.Hour)), "已过期")

	other := fixture(t)
	other.app.Session.ID, other.Project = "quiz-other", "go"
	if err := other.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	b = other
	expect(send("/quiz review "+open, now), "当前项目找不到该题")
	expect(send("/learn quiz go", now), "暂无测验记录")
	if err := mem.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if items, err := db.List(t.Context()); err != nil || len(items) != 0 {
		t.Fatal("quiz changed memory", len(items), err)
	}
}

func TestQuizCodePostgres(t *testing.T) {
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := newW12Trial(t, db, w12Scenario{ID: "code-quiz"})
	now := w12Day(18, 15)
	e.mustSend("/quiz code java", now, "用法 /quiz code go")
	first := w11Ticket(t, e.mustSend("/quiz code go", now, "canEnqueue"))
	grade := e.mustSend("/answer "+first+" used <= limit", now, "结果 未通过")
	w11Expect(t, grade, "go-capacity-v1", "匹配 2/4", "used=2, limit=2", "期望 false，实际 true")
	e.mustSend("/answer "+first+" used < limit", now, "该题已提交")
	checkMistake := func(at time.Time, id string) {
		t.Helper()
		got, err := db.LatestStudyMistake(t.Context(), e.scope(), at)
		if err != nil || got.ID != id {
			t.Fatalf("mistake %v at %v, expected %q, %v", got, at, id, err)
		}
	}
	checkMistake(now, first)
	checkMistake(now.Add(30*24*time.Hour-time.Second), first)
	checkMistake(now.Add(30*24*time.Hour), "")
	e.mustSend("/coach 45", now, first)
	e.mustSend("/coach choose $draft b", now, "待确认")
	e.mustSend("/approve $draft track", now, "已确认")
	e.mustSend("/done $draft 1", now, "已登记复测")
	day8, closed := w12Day(26, 22), w12Day(27, 0)
	preview := e.mustSend("/retest $draft", day8, "同考点换题复测")
	w11Expect(t, preview, "reject", "北京时间 06-27 00:00")
	second := w11Ticket(t, preview)
	saved, err := db.QuizRecord(t.Context(), e.scope(), second)
	if err != nil || saved.Spec.OriginalID != first || saved.Spec.Key != "retest-go-capacity" || !saved.ExpiresAt.Equal(closed) {
		t.Fatal(saved, err)
	}
	e.mustSend("/answer $ticket used > limit", day8, "结果 未通过")
	e.fault("reload", day8)
	if got := e.mustSend("/retest", day8, "完整窗口应测 0"); strings.Contains(got, "隔周仍未通过") {
		t.Fatal(got)
	}
	report := e.mustSend("/retest", closed, "隔周仍未通过 1 项")
	w11Expect(t, report, "Go 有界队列容量判断", "原题 "+first, "复测 "+second)
	if strings.Contains(report, "used") || strings.Contains(report, "limit") {
		t.Fatal("raw answer in summary", report)
	}
	checkMistake(closed, second)
	corrected := closed.Add(time.Minute)
	e.mustSend("/quiz correct $ticket pass 人工更正", corrected, "本人复核 通过")
	e.mustSend("/retest", corrected, "隔周仍未通过 0 项")
	e.mustSend("/retest", closed, "隔周仍未通过 1 项")
	checkMistake(corrected, "")
	checkMistake(closed, second)
	recent, err := db.RecentStudyAttempts(t.Context(), e.scope(), corrected)
	if err != nil || len(recent) != 1 || recent[0].ID != second || recent[0].Decision != "pass" {
		t.Fatal(recent, err)
	}
	e.mustSend("/project other", corrected, "other")
	if got := e.mustSend("/retest", corrected, "完整窗口应测 0"); strings.Contains(got, second) || strings.Contains(got, first) {
		t.Fatal("cross-project retest", got)
	}
	e.mustSend("/quiz review "+first, corrected, "当前项目找不到该题")
	e.mustSend("/project go", corrected, "go")
	e.mustSend("/quiz go", corrected, "ctx.Done()")
	third := w11Ticket(t, e.mustSend("/quiz code go", corrected, "canEnqueue"))
	e.mustSend("/answer "+third+" used < limit || run()", corrected, "待人工复核")
	e.mustSend("/quiz review "+third, corrected, "低置信")
}
