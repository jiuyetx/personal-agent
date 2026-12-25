package wechat

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"personal-agent/internal/postgres"
)

func TestTrialGuideHistoryAndGuards(t *testing.T) {
	at := w12Day(18, 15)
	b := fixture(t)
	b.db, b.Project = &postgres.Store{}, "go"
	p := &trialPair{Topic: "go", Minutes: 30, Started: at, CurrentID: "current", Delivered: true}
	s := &projectTrial{Active: p, Groups: map[string]trialGroup{p.key(): {Pairs: 3}}}
	b.Trials = map[string]*projectTrial{"go": s}
	run := func(line string) string {
		t.Helper()
		b.runTrial(t.Context(), line, "token", at)
		return b.Pending[len(b.Pending)-1].Text
	}
	w11Expect(t, run("/trial guide"), "未完成的自选配对")
	w11Expect(t, run("/trial vote current 10 a"), "/trial next")
	w11Expect(t, run("/trial guide"), "未完成的自选配对")
	p.CurrentID, p.Delivered = "manual", true
	w11Expect(t, run("/trial vote manual 20 采用"), "完整配对 4 组")
	if s.GuidePairs != 0 {
		t.Fatal("manual pair counted toward guide progress")
	}
	s.Active = &trialPair{Guided: true, Topic: "go", Minutes: 30, Started: at, CurrentID: "guided", Delivered: true}
	w11Expect(t, run("/trial guide"), "第 1 组，第 1 轮", "/trial vote guided 秒数 采用|时间|主题|其他")
	w11Expect(t, run("/trial vote guided 19 采用"), "/trial guide")
	w11Expect(t, run("/trial stats"), "第 1 组，第 2 轮", "/trial guide")
	w11Expect(t, run("/trial review"), "共 4 组")
	b.setProject("other")
	for i := range b.Pending {
		d := &b.Pending[i]
		if d.TrialID != "" || d.Review == nil || d.Review.Evaluation {
			t.Fatalf("unexpected delivery guard for %q", d.Text)
		}
		b.checkReview(d, at)
		if d.Text != staleReview {
			t.Fatal("stale project reply exposed", d.Text)
		}
	}
	b.setProject("go")
	at = at.Add(24 * time.Hour)
	if s.Active.expired(at.Add(-time.Nanosecond)) || !s.Active.expired(at) {
		t.Fatal("unexpected guide expiration boundary")
	}
	run("/trial stats go 30")
	if s.Active != nil || s.GuidePairs != 0 || s.Groups[p.key()].Pairs != 4 {
		t.Fatal("expired guide changed completed totals")
	}
}

func TestTrialGuidePostgres(t *testing.T) {
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := newW12Trial(t, db, w12Scenario{ID: "trial-guide", Profile: "fail"})
	at := w12Day(18, 15)
	var fail atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Swap(false) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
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
	recoverState := func() {
		t.Helper()
		if err := e.b.startLearning(t.Context(), db); err != nil {
			t.Fatal(err)
		}
	}
	issued := func() string { return e.b.Trials["go"].Active.CurrentID }
	before := e.counts(at)
	send("/trial guide extra", trialHelp)
	w11Expect(t, send("/trial guide", "练习通道取消"), "第 1 组，第 1 轮", "原推荐")
	first := issued()
	send("/trial guide", "正在发送")
	send("/trial vote "+first+" 10 采用", "没有对应的已送达")
	flush()
	w11Expect(t, send("/trial guide", "/trial vote "+first), "秒数 采用|时间|主题|其他")
	send("/trial vote "+first+" 10 采用", "/trial guide")
	send("/trial next 替换任务", "请发 /trial guide")
	flush()
	recoverState()
	send("/project private", "private")
	send("/trial stats", "暂无完整配对")
	send("/trial vote "+first+" 10 采用", "没有对应的已送达")
	send("/project go", "go")
	flush()

	w11Expect(t, send("/trial guide", "练习上下文超时"), "第 1 组，第 2 轮", "学习教练")
	failed := issued()
	e.b.Pending[0].Attempts = 4
	fail.Store(true)
	flush()
	recoverState()
	send("/trial vote "+failed+" 12 b", "没有对应的已送达")
	send("/trial guide", "练习上下文超时")
	second := issued()
	if second == failed {
		t.Fatal("reused undelivered preview")
	}
	flush()
	send("/trial guide", "/trial vote "+second+" 秒数 a|b")
	send("/trial vote "+second+" 12 b", "/trial guide 开始下一组")
	send("/trial vote "+second+" 12 b", "没有对应的已送达")
	recoverState()
	w11Expect(t, send("/trial guide", "练习取消信号"), "第 2 组，第 1 轮", "学习教练")
	flush()
	send("/trial vote "+issued()+" 20 时间", "/trial guide")
	w11Expect(t, send("/trial guide", "练习传递请求"), "第 2 组，第 2 轮", "原推荐")
	flush()
	send("/trial vote "+issued()+" 30 采用", guideComplete)
	recoverState()
	send("/trial guide", guideComplete)
	reply := send("/trial review go 30", "共 2 组")
	w11Expect(t, reply, "#2 教练先 · 30 秒 采用 / 20 秒 时间", "#1 原推荐先 · 10 秒 采用 / 12 秒 b")
	if s := e.b.Trials["go"]; s.GuidePairs != 2 || s.Active != nil || strings.Contains(reply, "练习通道取消") {
		t.Fatal("unexpected guided session", s)
	}
	if e.counts(at) != before || len(e.b.CoachUsage) != 0 || len(e.b.CoachProposals) != 0 {
		t.Fatal("guide affected learning or ordinary coach activity")
	}
}
