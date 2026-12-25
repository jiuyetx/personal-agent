package wechat

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/postgres"
)

func TestPairedTrialPostgres(t *testing.T) {
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := newW12Trial(t, db, w12Scenario{ID: "paired-trial", Profile: "fail"})
	at := w12Day(18, 15)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ret":0}`)
	}))
	defer server.Close()
	e.b.Account.Base = server.URL
	send := func(line, want string) string {
		t.Helper()
		return e.mustSend(line, at, want)
	}
	flush := func() {
		t.Helper()
		if err := e.b.flush(t.Context(), at); err != nil {
			t.Fatal(err)
		}
	}
	issued := func() string {
		return e.b.Trials["go"].Active.CurrentID
	}
	before := e.counts(at)
	send("/trial start go 9 练习", "10–120")
	send("/trial start Go 30 练习通道取消", "原推荐")
	first := issued()
	send("/trial vote "+first+" 20 采用", "没有对应的已送达")
	flush()
	send("/trial vote "+first+" 0 采用", "1–3600")
	send("/trial vote "+first+" 20 a", "原推荐用")
	send("/trial vote "+first+" 20 采用", "已记录第一轮")
	send("/trial vote "+first+" 20 采用", "没有对应的已送达")
	send("/trial stats", "暂无完整配对")
	send("/trial review", "暂无完整配对")
	if err := e.b.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	send("/project private", "private")
	send("/trial next 其他任务", "请先完成第一轮")
	send("/project go", "go")
	preview := send("/trial next 练习上下文超时", "学习教练")
	w11Expect(t, preview, "共 30 分钟", e.answerID)
	if strings.Contains(preview, "第 0 项") || strings.Contains(preview, "/approve") {
		t.Fatal(preview)
	}
	flush()
	send("/trial vote "+issued()+" 40 时间", "完整配对 1 组")
	w11Expect(t, send("/trial review", "共 1 组"), "+20.0 秒", "-100.0 个百分点", "仅原推荐 1 组")
	send("/trial start go 30 练习取消信号", "学习教练")
	flush()
	send("/trial vote "+issued()+" 10 b", "已记录第一轮")
	send("/trial next 练习传递请求", "原推荐")
	flush()
	second := issued()
	reply := send("/trial vote "+second+" 30 主题", "完整配对 2 组")
	w11Expect(t, reply, "原推荐 · 采用 1/2（50.0%） · 平均决策 25.0 秒", "学习教练 · 采用 1/2（50.0%） · 平均决策 25.0 秒", "时间 1", "主题 1")
	send("/trial vote "+second+" 30 主题", "没有对应的已送达")
	if err := e.b.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	w11Expect(t, send("/trial review go 30", "共 2 组"),
		"教练 1 组，原推荐 1 组，用时相同 0 组", "仅教练 1 组，仅原推荐 1 组",
		"#2 教练先 · 30 秒 主题 / 10 秒 b", "#1 原推荐先 · 20 秒 采用 / 40 秒 时间")
	send("/trial review go 45", "暂无完整配对")
	send("/project private", "private")
	send("/trial review go 30", "暂无完整配对")
	send("/project go", "go")
	send("/trial stats go 45", "暂无完整配对")
	send("/trial start java 30 JVM", "原推荐")
	flush()
	send("/trial vote "+issued()+" 20 采用", "已记录第一轮")
	preview = send("/trial next 练习并发", "学习教练")
	if strings.Contains(preview, e.answerID) {
		t.Fatal("used a different topic's quiz")
	}
	send("/trial stop", "结束当前试用")
	flush()
	send("/trial stats java 30", "暂无完整配对")
	send("/trial stats go 30", "完整配对 2 组")
	send("/trial start go 30 练习通道取消", "原推荐")
	flush()
	at = at.Add(24 * time.Hour)
	send("/trial vote "+issued()+" 25 采用", "没有对应的已送达")
	if e.counts(at) != before || len(e.b.CoachUsage) != 0 || len(e.b.CoachProposals) != 0 {
		t.Fatal("trial modified learning or regular coach activity")
	}
	send("/trial start go 30 再练一次", "暂停综合学习评价")
}

func TestTrialReviewLegacyAndRecentPairs(t *testing.T) {
	// The historical means are known, but the outcomes of individual
	// pairs cannot be inferred when only the two marginal totals remain.
	const key = "go · 30 分钟"
	g := trialGroup{Pairs: 2, Baseline: trialTotals{Accepted: 1, Seconds: 80}, Coach: trialTotals{Accepted: 2, Seconds: 60}}
	s := projectTrial{Last: key, Groups: map[string]trialGroup{key: g}}
	w11Expect(t, s.review(nil), "-10.0 秒", "+50.0 个百分点", "逐组比较覆盖 0/2")
	if strings.Contains(s.review(nil), "决策更快") {
		t.Fatal("invented historical outcomes")
	}
	for i := range 6 {
		r := trialResult{Baseline: trialFeedback{Seconds: 10, Choice: "采用"}, Coach: trialFeedback{Seconds: 10, Choice: "a"}}
		if i == 0 {
			r.Baseline.Choice, r.Coach.Choice = "主题", "其他"
		}
		g.add(r)
	}
	s.Groups[key] = g
	got := s.review(nil)
	w11Expect(t, got, "逐组比较覆盖 6/8", "用时相同 6 组", "双方 5 组，均跳过 1 组", "#8 原推荐先", "#4 原推荐先")
	if strings.Contains(got, "#3 ") || strings.Count(got, "原推荐先") != 5 {
		t.Fatal(got)
	}
}
