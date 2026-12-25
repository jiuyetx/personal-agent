package wechat

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/learning"
	"personal-agent/internal/postgres"
	"personal-agent/internal/quiz"
)

func TestCoachReviewScopesAndExpiry(t *testing.T) {
	now := w12Day(18, 15)
	scope := learning.Scope{Owner: "owner", Project: "go"}
	b := fixture(t)
	b.Project = scope.Project
	const key = "go · 30 分钟"
	g := trialGroup{}
	g.add(trialResult{Baseline: trialFeedback{20, "采用"}, Coach: trialFeedback{40, "时间"}})
	g.add(trialResult{Baseline: trialFeedback{30, "主题"}, Coach: trialFeedback{10, "b"}, CoachFirst: true})
	trial := &projectTrial{Last: key, Groups: map[string]trialGroup{key: g}, GuidePairs: 2,
		Active: &trialPair{Topic: "java", Minutes: 45, Started: now.Add(-24 * time.Hour)}}
	b.Trials = map[string]*projectTrial{"go": trial}
	b.CoachUsage = map[string]*coachUsage{"go": {Shown: 3, Selected: 2, Approved: 1}}
	b.Retests = map[string]retestCycle{
		"one":   {Project: "go", Baseline: "old", Ticket: "new", Practiced: w12Day(8, 15)},
		"two":   {Project: "go", Ticket: "pending", Practiced: w12Day(8, 15)},
		"three": {Project: "go", Practiced: w12Day(8, 15)},
		"other": {Project: "private", Practiced: w12Day(8, 15)},
	}
	repo := &retestGrades{grades: map[string]quiz.Judgment{
		"old":     testJudgment(quiz.Fail, w12Day(8, 15), false),
		"new":     testJudgment(quiz.Pass, w12Day(15, 15), true),
		"pending": testJudgment(quiz.Pending, w12Day(15, 15), true),
	}}
	ask := func(at time.Time, args ...string) string {
		t.Helper()
		reply, err := b.coachReview(t.Context(), scope, repo, args, at)
		if err != nil || len([]rune(reply)) > 1000 {
			t.Fatal(reply, err)
		}
		return reply
	}
	w11Expect(t, ask(now), "完整配对 2 组", "引导已完成 2/2 组", "采用意向差 +0.0 个百分点", "先看更快 2 组",
		"采纳率 1/3（33.3%）", "应测 3 项，缺测 1 项，待复核 1 项", "覆盖率 1/3（33.3%）", "通过率 1/1（100.0%）", "未通过→通过 1 项")
	if trial.Active == nil {
		t.Fatal("review changed the trial")
	}
	w11Expect(t, ask(now.Add(-time.Nanosecond)), "java · 45 分钟", "进行中的一组未计入", "暂无完整配对")
	for _, args := range [][]string{{"go", "45"}, {"java", "30"}} {
		got := ask(now, args...)
		w11Expect(t, got, "暂无完整配对", "采纳率 1/3", "覆盖率 1/3")
		if strings.Contains(got, "采用意向差") || strings.Contains(got, "引导已完成") {
			t.Fatal(got)
		}
	}
	repo.err = errors.New("unavailable")
	for _, args := range [][]string{{"go"}, {"go", "121"}, {"go", "9"}, {"go", "30", "extra"}, {"--", "30"}} {
		w11Expect(t, ask(now, args...), "用法 /coach review")
	}
	if reply, err := b.coachReview(t.Context(), scope, repo, nil, now); reply != "" || !errors.Is(err, repo.err) {
		t.Fatal("query failure returned a partial report", reply, err)
	}
}

func TestCoachReviewPostgres(t *testing.T) {
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := newW12Trial(t, db, w12Scenario{ID: "coach-review", Profile: "fail"})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ret":0}`)
	}))
	defer server.Close()
	e.b.Account.Base = server.URL
	now := w12Day(18, 15)
	send := func(line, want string) string {
		t.Helper()
		return e.mustSend(line, now, want)
	}
	flush := func() {
		t.Helper()
		if err := e.b.flush(t.Context(), now); err != nil {
			t.Fatal(err)
		}
	}
	before := e.counts(now)
	w11Expect(t, send("/coach review", "学习复盘 · go"), "/trial guide", "采纳率暂无数据", "覆盖率 暂无数据", "通过率 暂无数据")
	for _, step := range []w12Step{{Replay: true}, {From: "foreign"}, {From: "group"}} {
		step.Send = "/coach review"
		if got, _ := e.send(step, now); got != "" {
			t.Fatal("unauthorized or duplicate report", got)
		}
	}
	send("/coach review go 30 extra", "用法 /coach review")
	send("/trial guide", "第 1 组，第 1 轮")
	flush()
	send("/trial vote "+e.b.Trials["go"].Active.CurrentID+" 30 时间", "已记录第一轮")
	send("/coach review", "进行中的一组未计入")
	send("/trial guide", "第 1 组，第 2 轮")
	flush()
	send("/trial vote "+e.b.Trials["go"].Active.CurrentID+" 15 a", "完整配对 1 组")
	w11Expect(t, send("/coach review Go 30", "引导已完成 1/2 组"), "-15.0 秒", "+100.0 个百分点", "采纳率暂无数据")
	if e.counts(now) != before || len(e.b.CoachUsage) != 0 || len(e.b.CoachProposals) != 0 || len(e.b.Jobs) != 0 {
		t.Fatal("review or trial changed formal usage or queued a model request")
	}
	send("/coach 45", "/coach choose")
	flush()
	send("/coach choose $draft b", "待确认")
	send("/approve $draft track", "已确认")
	send("/done $draft 1", "已登记复测")
	flush()
	now = w12Day(25, 15)
	e.fault("refresh", now)
	send("/retest $draft", "同考点换题复测")
	send("/answer $ticket A", "结果 通过")
	w11Expect(t, send("/coach review", "采纳率 1/1（100.0%）"), "应测 0 项", "覆盖率 暂无数据", "未结束")
	now = w12Day(27, 0)
	e.fault("refresh", now)
	e.fault("reload", now)
	before = e.counts(now)
	got := send("/coach review", "前后判定可核对 1/1 项")
	w11Expect(t, got, "完整配对 1 组", "采纳率 1/1（100.0%）", "通过率 1/1（100.0%）", "未通过→通过 1 项")
	if strings.Contains(got, e.answerID) || strings.Contains(got, "练习通道取消") || e.counts(now) != before {
		t.Fatal("summary leaked raw content or changed learning state", got)
	}
	queued := e.b.Pending[len(e.b.Pending)-1]
	send("/project private", "private")
	e.b.checkReview(&queued, now)
	if queued.Text != staleReview {
		t.Fatal("report leaked to another project", queued.Text)
	}
	w11Expect(t, send("/coach review go 30", "暂无完整配对"), "采纳率暂无数据", "应测 0 项")
	// A new project should be usable before the first formal plan or quiz.
	send("/trial guide", "第 1 组，第 1 轮")
	flush()
	send("/trial vote "+e.b.Trials["private"].Active.CurrentID+" 18 采用", "已记录第一轮")
	preview := send("/trial guide", "近 30 天暂无可用答卷")
	if strings.Contains(preview, e.answerID) {
		t.Fatal("used a different project's answer")
	}
	flush()
	send("/trial vote "+e.b.Trials["private"].Active.CurrentID+" 12 b", "完整配对 1 组")
	w11Expect(t, send("/coach review", "引导已完成 1/2 组"), "-6.0 秒", "采纳率暂无数据", "应测 0 项")
	send("/project go", "go")
	send("/quiz correct $quiz pass 更正原答卷", "本人复核 通过")
	w11Expect(t, send("/coach review", "未通过→通过 0 项"), "-15.0 秒", "完整配对 1 组")
	queued = e.b.Pending[len(e.b.Pending)-1]
	e.fault("old-index", now)
	e.b.checkReview(&queued, now)
	if queued.Text != evaluationHeld {
		t.Fatal("stale report delivered", queued.Text)
	}
	send("/coach review", evaluationHeld)
	e.fault("refresh", now)
	send("/coach review go 30", "前后判定可核对 1/1 项")
}
