package wechat

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/diagnosis"
	"personal-agent/internal/learning"
	"personal-agent/internal/planner"
	"personal-agent/internal/postgres"
	"personal-agent/internal/quiz"
)

func TestRetestRoadmapRates(t *testing.T) {
	scope := learning.Scope{Owner: "owner", Project: "go"}
	b := &bot{}
	b.Retests = make(map[string]retestCycle)
	repo := &retestGrades{grades: make(map[string]quiz.Judgment)}
	practiced, day7, closed := w12Day(18, 15), w12Day(25, 15), w12Day(27, 0)
	for i, skill := range []string{"go-cancel", "java-happens-before", "postgres-outbox", "rag-evidence", "go-context"} {
		base, ticket := fmt.Sprintf("base%d", i), fmt.Sprintf("test%d", i)
		c := retestCycle{Project: scope.Project, Baseline: base, Practiced: practiced}
		topic, _, _ := strings.Cut(skill, "-")
		repo.grades[base] = quiz.Judgment{Topic: topic, Key: skill, Version: "1", Decision: quiz.Fail, SubmittedAt: practiced}
		if i < 4 {
			c.Ticket = ticket
			d := quiz.Pass
			if i == 3 {
				d = quiz.Fail
			}
			repo.grades[ticket] = quiz.Judgment{Topic: topic, Key: "retest-" + skill, OriginalID: base, Version: "1", Decision: d, SubmittedAt: day7}
		}
		b.Retests[base] = c
	}
	report := func() string {
		t.Helper()
		got, err := b.retestReport(t.Context(), scope, repo, closed)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	w11Expect(t, report(), "应测 5 项，已有效复测 4 项，缺测 1 项", "覆盖率 4/5（80.0%）", "通过率 3/4（75.0%）",
		"未通过→通过 3 项", "隔周仍未通过 1 项", "RAG 输入证据完整性", "原题 base3 · 复测 test3")
	valid := repo.grades["test3"]
	for _, change := range []func(*quiz.Judgment){
		func(j *quiz.Judgment) { j.Key = "rag-evidence" },
		func(j *quiz.Judgment) { j.Topic = "java" },
		func(j *quiz.Judgment) { j.Version = "2" },
		func(j *quiz.Judgment) { j.OriginalID = "base0" },
		func(j *quiz.Judgment) { j.SubmittedAt = w12Day(24, 0).Add(-time.Nanosecond) },
		func(j *quiz.Judgment) { j.SubmittedAt = closed },
	} {
		j := valid
		change(&j)
		repo.grades["test3"] = j
		w11Expect(t, report(), "覆盖率 3/5（60.0%）", "隔周仍未通过 0 项")
	}
}

func TestDiagnosticPracticeOrdering(t *testing.T) {
	at := w12Day(18, 15)
	for i, p := range newCoachProposal("go", at, diagnosis.Recommend(45, nil, nil, true)).Options {
		step := 2 - i
		b := fixture(t)
		b.Project = "go"
		b.Plans = []planner.Run{p}
		if plan, _ := b.diagnosticStep(p.ID); plan != nil {
			t.Fatal("unapproved diagnosis")
		}
		b.Plans[0].Status = planner.Approved
		plan, actual := b.diagnosticStep(p.ID)
		if plan == nil || actual != step {
			t.Fatal("missing diagnostic step")
		}
		w11Expect(t, plan.Steps[step-1].Task, "/quiz diagnose "+p.ID)
		complete := fmt.Sprintf("/done %s %d", p.ID, step)
		if i == 0 {
			reply, _ := b.progressCommand(complete, at)
			w11Expect(t, reply, "暂未登记复测")
		}
		ref := plan.Practice[step]
		ref.Baseline = "000000000abc"
		plan.Practice[step] = ref
		submitted := at.AddDate(0, 0, 1)
		if b.diagnosticGrade("another", quiz.Pass, submitted) != "" {
			t.Fatal("unrelated quiz changed plan")
		}
		w11Expect(t, b.diagnosticGrade(ref.Baseline, quiz.Pending, submitted), "待复核")
		if len(b.Retests) != 0 {
			t.Fatal("premature retest")
		}
		reply := b.diagnosticGrade(ref.Baseline, quiz.Fail, submitted)
		practiced := submitted
		if i == 1 {
			w11Expect(t, reply, complete)
			practiced = at.AddDate(0, 0, 2)
			reply, _ = b.progressCommand(complete, practiced)
		}
		w11Expect(t, reply, "已登记复测")
		if b.diagnosticGrade(ref.Baseline, quiz.Pass, submitted) != "" || len(b.Retests) != 1 || !b.Retests[p.ID].Practiced.Equal(practiced) {
			t.Fatal("incorrect date or repeated registration", b.Retests)
		}
	}
}

func TestCoachDiagnosticPostgres(t *testing.T) {
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := newW12Trial(t, db, w12Scenario{ID: "diagnose-first"})
	now, day6, day7, closed := w12Day(18, 15), w12Day(24, 15), w12Day(25, 15), w12Day(27, 0)
	e.mustSend("/coach 45", now, "暂无可用答卷")
	e.mustSend("/coach choose $draft b", now, "/quiz diagnose")
	plan := e.b.Plans[len(e.b.Plans)-1].ID
	diagnose := "/quiz diagnose " + plan
	e.mustSend(diagnose, now, "没有该计划的已确认诊断步骤")
	e.mustSend("/approve $draft track", now, "已确认")
	e.mustSend(diagnose+" unknown", now, "请明确诊断考点")
	original := w11Ticket(t, e.mustSend(diagnose, now, "计划诊断题"))
	e.fault("reload", now)
	e.mustSend(diagnose+" java", now, original)
	e.mustSend("/project other", now, "other")
	e.mustSend(diagnose, now, "没有该计划的已确认诊断步骤")
	e.mustSend("/project go", now, "go")
	e.mustSend("/done $draft 1", now, "暂未登记复测")
	e.mustSend("/answer "+original+" 无法确定", now, "诊断答卷待复核")
	if len(e.b.Retests) != 0 {
		t.Fatal("pending answer entered denominator")
	}
	e.mustSend("/quiz correct "+original+" fail 未考虑取消", now, "已登记复测")
	e.mustSend(diagnose, now, "不能重选诊断题")
	e.mustSend("/retest $draft", day6, "同考点换题复测")
	expired := e.b.Retests[plan].Ticket
	current := w11Ticket(t, e.mustSend("/retest $draft", day7, "同考点换题复测"))
	if current == expired {
		t.Fatal("unanswered ticket not renewed")
	}
	e.mustSend("/answer "+expired+" A", day7, "已过期")
	e.mustSend("/answer "+current+" C", day7, "结果 未通过")
	e.mustSend("/answer "+current+" A", day7, "该题已提交")
	e.fault("reload", day7)
	e.mustSend("/retest $draft", day7, "结果 未通过")
	if e.b.Retests[plan].Ticket != current {
		t.Fatal("first attempt replaced")
	}
	got := e.mustSend("/retest", closed, "隔周仍未通过 1 项")
	w11Expect(t, got, "Go 通道发送与取消", "原题 "+original, "复测 "+current, "覆盖率 1/1", "通过率 0/1")
}
