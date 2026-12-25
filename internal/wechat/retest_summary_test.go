package wechat

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/learning"
	"personal-agent/internal/postgres"
	"personal-agent/internal/quiz"
)

type retestGrades struct {
	scope  learning.Scope
	at     time.Time
	calls  int
	ids    []string
	grades map[string]quiz.Judgment
	err    error
}

func (r *retestGrades) Decisions(_ context.Context, s learning.Scope, ids []string, at time.Time) (map[string]quiz.Judgment, error) {
	r.scope, r.at, r.ids = s, at, ids
	r.calls++
	out := make(map[string]quiz.Judgment)
	for _, id := range ids {
		if v, ok := r.grades[id]; ok && !v.SubmittedAt.After(at) {
			out[id] = v
		}
	}
	return out, r.err
}

func testJudgment(d quiz.Decision, at time.Time, retest bool) quiz.Judgment {
	key := "go-cancel"
	if retest {
		key = "retest-" + key
	}
	return quiz.Judgment{Decision: d, SubmittedAt: at, Key: key, Version: "1", Topic: "go"}
}

func TestRetestSummaryScopedGrades(t *testing.T) {
	scope := learning.Scope{Owner: "test", Project: "go"}
	at := w12Day(18, 0)
	past, active := w12Day(9, 23), w12Day(11, 8)
	b := &bot{}
	b.Retests = map[string]retestCycle{
		"improved":  {Project: "go", Practiced: past, Baseline: "a", Before: quiz.Pass, Ticket: "b"},
		"regressed": {Project: "go", Practiced: past, Baseline: "c", Before: quiz.Fail, Ticket: "d"},
		"unchanged": {Project: "go", Practiced: past, Baseline: "e", Ticket: "f"},
		"unknown":   {Project: "go", Practiced: past, Baseline: "g", Before: quiz.Fail, Ticket: "h"},
		"no-grade":  {Project: "go", Practiced: past, Baseline: "i", Before: quiz.Pass, Ticket: "j"},
		"pending":   {Project: "go", Practiced: past, Baseline: "k", Ticket: "l"},
		"missing":   {Project: "go", Practiced: past},
		"open":      {Project: "go", Practiced: active, Ticket: "m"},
		"ready":     {Project: "go", Practiced: active},
		"later":     {Project: "go", Practiced: w12Day(16, 8)},
		"private":   {Project: "other", Practiced: past, Baseline: "outside", Ticket: "private"},
		"future":    {Project: "go", Practiced: at.Add(time.Minute), Ticket: "future"},
	}
	pre := func(d quiz.Decision) quiz.Judgment { return testJudgment(d, past, false) }
	post := func(d quiz.Decision) quiz.Judgment { return testJudgment(d, w12Day(17, 13), true) }
	repo := &retestGrades{grades: map[string]quiz.Judgment{
		"a": pre(quiz.Fail), "b": post(quiz.Pass), "c": pre(quiz.Pass), "d": post(quiz.Fail),
		"e": pre(quiz.Pass), "f": post(quiz.Pass), "h": post(quiz.Pass), "i": pre(quiz.Pending), "j": post(quiz.Fail),
		"k": pre(quiz.Pass), "l": post(quiz.Pending), "m": post(quiz.Pending),
	}}
	s, err := b.retestSummary(t.Context(), scope, repo, at)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(repo.ids)
	if repo.calls != 1 || repo.scope != scope || !repo.at.Equal(at) || !slices.Equal(repo.ids, strings.Fields("a b c d e f g h i j k l m")) {
		t.Fatalf("unexpected batch: %+v", repo)
	}
	if s.Eligible != 7 || s.Covered != 5 || s.Passed != 3 || s.Missing != 1 || s.Pending != 1 || s.OpenPending != 1 ||
		s.Paired != 3 || s.Improved != 1 || s.Regressed != 1 || len(s.open) != 2 {
		t.Fatalf("wrong summary: %+v", s)
	}
	text, err := b.retestReport(t.Context(), scope, repo, at)
	if err != nil {
		t.Fatal(err)
	}
	w11Expect(t, text, "覆盖率 5/7（71.4%）", "通过率 3/5（60.0%）", "仍在窗口内待复核 1 项", "有 2 项无法核实原答卷判定",
		"未通过→通过 1 项，通过→未通过 1 项", "2031-06-18 · 可作答 · /retest ready", "2031-06-23 · /retest later")
	repo.err = errors.New("grades unavailable")
	if reply, err := b.retestReport(t.Context(), scope, repo, at); !errors.Is(err, repo.err) || reply != "" {
		t.Fatalf("lookup failure became a report: %s, %v", reply, err)
	}
}

func TestRetestSummaryWindow(t *testing.T) {
	b := &bot{}
	b.Retests = map[string]retestCycle{"plan": {Project: "go", Practiced: w12Day(9, 23).UTC()}}
	scope := learning.Scope{Owner: "test", Project: "go"}
	repo := &retestGrades{}
	for _, tc := range []struct {
		at            time.Time
		ready, closed bool
	}{
		{w12Day(15, 0).Add(-time.Nanosecond), false, false},
		{w12Day(15, 0), true, false},
		{w12Day(18, 0).Add(-time.Nanosecond), true, false},
		{w12Day(18, 0), false, true},
	} {
		reply, err := b.retestReport(t.Context(), scope, repo, tc.at.UTC())
		if err != nil || strings.Contains(reply, "可作答") != tc.ready || strings.Contains(reply, "/retest plan") == tc.closed {
			t.Fatalf("at %v: %q, %v", tc.at, reply, err)
		}
		if tc.closed {
			w11Expect(t, reply, "缺测 1 项", "覆盖率 0/1（0.0%）", "通过率 暂无数据")
		} else {
			w11Expect(t, reply, "完整窗口应测 0 项", "覆盖率 暂无数据")
		}
	}
}

func TestRetestSummaryPostgres(t *testing.T) {
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := newW12Trial(t, db, w12Scenario{ID: "retest-summary", Profile: "fail"})
	now, day7, closed := w12Day(18, 15), w12Day(25, 15), w12Day(27, 0)
	e.mustSend("/coach 45", now, "/coach choose")
	e.mustSend("/coach choose $draft b", now, "待确认")
	e.mustSend("/approve $draft track", now, "已确认")
	e.mustSend("/done $draft 1", now, "已登记复测")
	e.mustSend("/retest $draft", day7, "同考点换题复测")
	e.mustSend("/answer $ticket A", day7, "结果 通过")
	e.mustSend("/retest", closed, "未通过→通过 1 项")
	correction := closed.Add(time.Hour)
	e.mustSend("/quiz correct $quiz pass 纠正原答卷", correction, "本人复核 通过")
	e.mustSend("/retest", correction, "未通过→通过 0 项，通过→未通过 0 项")
	e.mustSend("/quiz correct $ticket fail 纠正复测", correction.Add(time.Minute), "本人复核 未通过")
	e.mustSend("/retest", correction.Add(time.Minute), "通过→未通过 1 项")
	// Replaying an earlier observation must not see either later correction.
	e.mustSend("/retest", closed, "未通过→通过 1 项")
	e.mustSend("/project other", correction.Add(time.Hour), "other")
	e.mustSend("/retest", correction.Add(time.Hour), "完整窗口应测 0 项")
}
