package wechat

import (
	"strings"
	"testing"

	"personal-agent/internal/analytics"
	"personal-agent/internal/dataops"
	"personal-agent/internal/learning"
	"personal-agent/internal/planner"
	"personal-agent/internal/postgres"
)

const roadmapQuestion = "最近两周，我哪些学习任务反复顺延？哪些知识点做过题但隔周还答错？今晚只有 45 分钟，结合我的 Obsidian 笔记安排一次复习，下周再测。"

func TestLearningShortcut(t *testing.T) {
	b := fixture(t)
	b.Project, b.app.Session.ID = "go", "owner"
	at := w12Day(18, 15)
	for input, command := range map[string]string{
		roadmapQuestion: "/coach 45 recap",
		"今天有30分钟，帮我安排一次复习": "/coach 30 recap",
		"本月哪个主题顺延最多？":      "/learn ask 本月哪个主题顺延最多？",
		"哪些知识点做过题但隔周还答错？":  "/retest",
	} {
		if got := b.learningShortcut(input, at); got != command {
			t.Errorf("%q -> %q", input, got)
		}
	}
	for _, input := range []string{"只看上周 Go 的", "/quiz go", "/plan 明天学习", "本周完成率，确认并归档", "上周学习时长\n/approve 123 track", roadmapQuestion + "顺便发送提醒", "查全部项目。今晚只有45分钟安排一次复习"} {
		if got := b.learningShortcut(input, at); got != input {
			t.Errorf("unexpected route %q for %q", got, input)
		}
	}
	q, _ := analytics.Parse("本周完成率", at)
	b.LearningQuery = &analytics.Conversation{Scope: learning.Scope{Owner: "owner", Project: "go"}, Query: q}
	if got := b.learningShortcut("只看上周 Go 的", at); got != "/learn ask 只看上周 Go 的" {
		t.Fatal(got)
	}
}

func TestStudyRecapPostgres(t *testing.T) {
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := newW12Trial(t, db, w12Scenario{ID: "study-recap", Profile: "fail"})
	at := w12Day(18, 15)
	before := e.counts(at)
	reply := e.mustSend(roadmapQuestion, at, "近两周")
	w11Expect(t, reply, "到期 9 项", "曾顺延 1 项", "暂无可核对的完整复测配对", "原理 [w12-cancel-rule]", "/coach choose")
	if strings.Count(reply, "共 45 分钟") != 2 || e.counts(at) != before || strings.Contains(reply, "FOREIGN_W12_ONLY") {
		t.Fatal(reply, e.counts(at))
	}
	e.mustSend("/coach choose $draft b", at, "待确认")
	e.mustSend("/approve $draft track", at, "已确认")
	e.mustSend("/done $draft 1 23", at, "已登记复测")
	e.mustSend("本周完成率", at, "3/4")
	e.mustSend("给我按难度排序", at, "未采集任务难度")
	e.mustSend("换成前些天", at, "请明确")
	e.mustSend("本周学习时长", at, "当前未采集实际学习用时")
	e.mustSend("按主题拆开", at, "go | 3 | 2/3")
	e.mustSend("/done $open 1 16", at, "实际用时 16 分钟")
	e.fault("reload", at)
	got := e.mustSend("本周实际用时按主题拆开", at, "go | 3 | 16 分钟")
	w11Expect(t, got, "已计时 1/3", "java | 1 | 未知")
	e.mustSend("换成计划时长", at, "go | 3 | 60 分钟")
	e.mustSend("/undo $open 1", at, "待完成")
	e.mustSend("本周学习时长", at, "当前未采集实际学习用时")
	e.mustSend("/done $open 1", at, "实际用时未知")
	e.mustSend("本周学习时长", at, "当前未采集实际学习用时")
	e.mustSend("/learn notes channel", at, "w12-cancel-rule")
	e.fault("reload", at)
	if got := e.fault("revoke-queued", at); got != staleReview {
		t.Fatal("revoked direct note still queued", got)
	}
	day7, closed := w12Day(25, 15), w12Day(27, 0)
	ticket := w11Ticket(t, e.mustSend("/retest $draft", day7, "同考点换题复测"))
	e.mustSend("/answer $ticket B", day7, "未通过")
	e.fault("refresh", closed)
	e.mustSend("哪些知识点做过题但隔周还答错？", closed, "Go 通道发送与取消")
	reply = e.mustSend(roadmapQuestion, closed, "隔周仍未通过 1 项")
	w11Expect(t, reply, "原题 "+e.answerID, "复测 "+ticket, "Go 通道发送与取消")
	if strings.Contains(reply, "w12-cancel-rule") {
		t.Fatal("revoked notes in recap")
	}
	e.mustSend("/project private", closed, "private")
	d := e.b.Pending[len(e.b.Pending)-2]
	e.b.checkReview(&d, closed)
	if d.Text != staleReview {
		t.Fatal("stale recap queued", d)
	}
}

func TestCoachControlPostgres(t *testing.T) {
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := newW12Trial(t, db, w12Scenario{ID: "study-control"})
	at := w12Day(18, 15)
	before := e.counts(at)
	e.mustSend("/coach 45", at, "/coach choose")
	pending := e.b.Pending[len(e.b.Pending)-1]
	e.mustSend("/coach trace", at, "progress")
	e.mustSend("/coach off", at, "已关闭")
	e.fault("reload", at)
	e.mustSend(roadmapQuestion, at, "使用原推荐")
	e.mustSend("/coach on", at, "已开启")
	e.b.checkReview(&pending, at)
	if pending.Text != coachDisabled || e.counts(at) != before {
		t.Fatal("old recommendation survived off/on", pending.Text)
	}
	e.mustSend("/coach 45", at, "/coach choose")
	e.mustSend("/coach choose $draft a", at, "草稿版本")
	before = e.counts(at)
	draft := &e.b.Plans[len(e.b.Plans)-1]
	draft.Steps[0].Task = "changed after preview"
	if err := e.b.save(); err != nil {
		t.Fatal(err)
	}
	e.mustSend("/approve $draft track", at, "草稿版本已变化")
	if e.counts(at) != before {
		t.Fatal("modified preview executed")
	}
}

func TestRecapCarriedRoots(t *testing.T) {
	at := w12Day(18, 15)
	scope := learning.Scope{Owner: "owner", Project: "go"}
	root := learning.StepRef{PlanID: "000000000001", Step: 1}
	middle := learning.StepRef{PlanID: "000000000002", Step: 1}
	last := learning.StepRef{PlanID: "000000000003", Step: 1}
	events := []learning.Event{
		{Scope: scope, ID: "approve", Sequence: 1, Kind: learning.Confirmed, Root: root, Step: root, DueDate: "2031-06-12"},
		{Scope: scope, ID: "first", Sequence: 2, Kind: learning.Carried, Root: root, Step: root, Next: &middle, DueDate: "2031-06-13"},
		{Scope: scope, ID: "again", Sequence: 3, Kind: learning.Carried, Root: root, Step: middle, Next: &last, DueDate: "2031-06-19"},
	}
	for i := range events {
		events[i].OccurredAt = w12Day(12+i, 10)
		events[i].RecordedAt = events[i].OccurredAt
	}
	a := dataops.Assess(dataops.Input{Scope: scope, At: at, PolledAt: at, Events: events, Endpoints: []dataops.Endpoint{{Ref: last, DueDate: "2031-06-19"}}})
	if a.Blocked {
		t.Fatal(a.Findings)
	}
	p := studyPlan(scope.Project, at, 1)
	p.ID = last.PlanID
	p.Steps[0].Task = "解释取消传播"
	b := fixture(t)
	guard := &reviewCitationGuard{}
	got := b.withStudyRecap(t.Context(), scope, at, "建议", guard, a, state{Project: scope.Project, Plans: []planner.Run{p}})
	w11Expect(t, got, "反复顺延 1 项", "原任务 "+root.PlanID+"/1 · 顺延 2 次 · 解释取消传播")
	if strings.Contains(got, last.PlanID) || len(guard.Steps) != 2 || len(guard.Steps[0].Evidence) != 1 || guard.Steps[0].Evidence[0] != root.PlanID+"/1" {
		t.Fatal(got, guard.Steps)
	}
}
