package wechat

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/analytics"
	"personal-agent/internal/learning"
	"personal-agent/internal/planner"
	"personal-agent/internal/postgres"
)

func TestLearningAnalyticsPostgres(t *testing.T) {
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Wednesday, with two due days in the current week.
	at := analyticsDay(17, 18)
	b := fixture(t)
	b.app.Session.ID, b.Project = "metrics-coach", "go"
	legacy := studyPlan("go", analyticsDay(9, 8), 1)
	legacy.Status = planner.Approved
	b.Plans = []planner.Run{legacy}
	if err := b.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	scope := learning.Scope{Owner: b.app.Session.ID, Project: "go"}
	seedAnalytics(t, db, scope, 0)
	alt := learning.Scope{Owner: scope.Owner, Project: "java"}
	seedAnalytics(t, db, alt, 1)
	outsider := fixture(t)
	outsider.app.Session.ID = "metrics-other-owner"
	if err := outsider.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	seedAnalytics(t, db, learning.Scope{Owner: outsider.app.Session.ID, Project: scope.Project}, 1)

	// Independently enumerated totals for each cohort and each seed.
	type cohort struct {
		start, end string
		want       [2]analytics.Counts
	}
	cohorts := []cohort{
		{"2030-04-08", "2030-04-15", [2]analytics.Counts{{Due: 4, Completed: 3, OnTime: 2, Late: 2, Carried: 1, Carries: 2}, {Due: 4, Completed: 2, OnTime: 1, Late: 1, Carried: 1, Carries: 1}}},
		{"2030-04-15", "2030-04-22", [2]analytics.Counts{{Due: 2, Completed: 1, OnTime: 1}, {Due: 2, Completed: 2, OnTime: 1, Late: 1, Carried: 1, Carries: 1}}},
		{"2030-04-01", "2030-05-01", [2]analytics.Counts{{Due: 7, Completed: 5, OnTime: 4, Late: 2, Carried: 1, Carries: 2}, {Due: 7, Completed: 4, OnTime: 2, Late: 2, Carried: 2, Carries: 2}}},
		{"2030-04-16", "2030-04-17", [2]analytics.Counts{{Due: 1, Completed: 1, OnTime: 1}, {Due: 1, Completed: 1, Late: 1, Carried: 1, Carries: 1}}},
		{"2030-04-11", "2030-04-18", [2]analytics.Counts{{Due: 3, Completed: 1, OnTime: 2}, {Due: 3, Completed: 2, OnTime: 1, Late: 1, Carried: 1, Carries: 1}}},
		{"2030-04-08", "2030-04-11", [2]analytics.Counts{{Due: 3, Completed: 3, OnTime: 1, Late: 2, Carried: 1, Carries: 2}, {Due: 3, Completed: 2, OnTime: 1, Late: 1, Carried: 1, Carries: 1}}},
		{"2030-04-14", "2030-04-15", [2]analytics.Counts{{Due: 1, OnTime: 1}, {Due: 1}}},
		{"2030-04-17", "2030-04-18", [2]analytics.Counts{}},
		{"2030-04-01", "2030-04-08", [2]analytics.Counts{{Due: 1, Completed: 1, OnTime: 1}, {Due: 1}}},
		{"2030-03-01", "2030-04-01", [2]analytics.Counts{}},
	}
	cases := []struct {
		question string
		metric   analytics.Metric
		cohort   int
	}{
		{"上周完成率", analytics.CompletionRate, 0},
		{"请问上一周的按时完成率是多少？", analytics.OnTimeRate, 0},
		{"上星期到期任务数", analytics.Due, 0},
		{"上周我完成了多少任务", analytics.Completed, 0},
		{"帮我查上周顺延率", analytics.CarryRate, 0},
		{"上周多少任务曾顺延", analytics.Carried, 0},
		{"上周一共顺延了多少次", analytics.Carries, 0},
		{"上周有多少任务逾期补完", analytics.Late, 0},
		{"这周学习进度怎么样", analytics.Overview, 1},
		{"本周有多少项按时完成", analytics.OnTime, 1},
		{"本周到期多少项", analytics.Due, 1},
		{"帮我查一下本周有几项任务顺延了", analytics.Carried, 1},
		{"本月的任务完成率", analytics.CompletionRate, 2},
		{"这个月有多少任务到期", analytics.Due, 2},
		{"本月按时完成任务数", analytics.OnTime, 2},
		{"这个月顺延了几次", analytics.Carries, 2},
		{"本月逾期补完数", analytics.Late, 2},
		{"昨日完成了几项", analytics.Completed, 3},
		{"昨天顺延率", analytics.CarryRate, 3},
		{"昨天的准时完成率是多少", analytics.OnTimeRate, 3},
		{"近7天学习情况", analytics.Overview, 4},
		{"最近7天多少项按时完成", analytics.OnTime, 4},
		{"近7天有多少任务顺延", analytics.Carried, 4},
		{"2030-04-08至2030-04-10的顺延次数", analytics.Carries, 5},
		{"查一下2030-04-08到2030-04-10的逾期补完", analytics.Late, 5},
		{"2030-04-14任务完成率", analytics.CompletionRate, 6},
		{"2030-04-14的按时完成数", analytics.OnTime, 6},
		{"今日学习概览", analytics.Overview, 7},
		{"2030-04-01~2030-04-07完成任务数", analytics.Completed, 8},
		{"上个月的顺延任务数", analytics.Carried, 9},
	}
	for _, tc := range cases {
		t.Run(tc.question, func(t *testing.T) {
			c := cohorts[tc.cohort]

			got, err := analytics.Parse(tc.question, at)
			if err != nil || got != (analytics.Query{Metric: tc.metric, Start: c.start, End: c.end}) {
				t.Fatalf("parsed %+v, err=%v", got, err)
			}
			for i, s := range []learning.Scope{scope, alt} {
				res, err := db.LearningMetrics(t.Context(), s, got, at)
				if err != nil || res != c.want[i] {
					t.Fatalf("seed %d: got %+v, want %+v, err=%v", i, res, c.want[i], err)
				}
			}
		})
	}
	for _, week := range []int{8, 15} {
		weekAt := analyticsDay(week, 12)
		q, err := analytics.Parse(weekAt.Format(time.DateOnly)+"到"+weekAt.AddDate(0, 0, 6).Format(time.DateOnly)+"学习进度", at)
		if err != nil {
			t.Fatal(err)
		}
		counts, err := db.LearningMetrics(t.Context(), scope, q, at)
		report, err2 := db.LearningReport(t.Context(), scope, weekAt, at)
		if err != nil || err2 != nil || counts != (analytics.Counts{Due: int64(report.Due), Completed: int64(report.Completed), OnTime: int64(report.OnTime), Late: int64(report.Late), Carried: int64(report.Carried), Carries: int64(report.Carries)}) {
			t.Fatal(counts, report, err, err2)
		}
	}
	msg := inbound(t)
	msg.Items[0].Text.Text = "/learn ask 上周完成率"
	wrong := msg
	wrong.From = "someone-else"
	if err := b.acceptAt(t.Context(), wrong, at); err != nil || len(b.Pending) != 0 {
		t.Fatal(err, b.Pending)
	}
	if err := b.acceptAt(t.Context(), msg, at); err != nil || len(b.Pending) != 1 || !strings.Contains(b.Pending[0].Text, "3/4（75.0%）") {
		t.Fatal(err, b.Pending)
	}
	if err := b.acceptAt(t.Context(), msg, at); err != nil || len(b.Pending) != 1 {
		t.Fatal(err, b.Pending)
	}
	t.Run("carry questions", func(t *testing.T) {
		checkCarryQuestions(t, db, at)
	})
}

func analyticsDay(day, hour int) time.Time {
	return time.Date(2030, 4, day, hour, 0, 0, 0, china)
}

func seedAnalytics(t *testing.T, db *postgres.Store, scope learning.Scope, seed int) {
	t.Helper()
	type sample struct {
		day      int
		outcomes [2]string
	}
	for _, item := range []sample{
		{2, [2]string{"on", "open"}}, {8, [2]string{"on", "carry-open"}},
		{9, [2]string{"late", "on"}}, {10, [2]string{"carry-twice", "late"}},
		{14, [2]string{"revoke-late", "open"}}, {15, [2]string{"revoke", "on"}},
		{16, [2]string{"on", "carry-late"}}, {17, [2]string{"on", "on"}},
		{22, [2]string{"on", "on"}},
	} {
		root := learning.StepRef{PlanID: fmt.Sprintf("seed-%d", item.day), Step: 1}
		step := root
		var events []learning.Event
		record := func(kind learning.EventKind, stamp time.Time, due string, next *learning.StepRef) {
			events = append(events, learning.Event{Scope: scope, Kind: kind, Root: root, Step: step, DueDate: due, Next: next, OccurredAt: stamp, RecordedAt: stamp})
		}
		d := item.day
		record(learning.Confirmed, analyticsDay(d, 8), analyticsDay(d, 8).Format(time.DateOnly), nil)
		done := func(day, hour int) { record(learning.Completed, analyticsDay(day, hour), "", nil) }
		carry := func(day int) {
			n := learning.StepRef{PlanID: fmt.Sprintf("%s-moved-%d", root.PlanID, day), Step: 1}
			record(learning.Carried, analyticsDay(day, 12), analyticsDay(day+1, 12).Format(time.DateOnly), &n)
			step = n
		}
		switch item.outcomes[seed] {
		case "on":
			done(d, 18)
		case "late":
			done(d+1, 10)
		case "revoke":
			done(d, 18)
			record(learning.Undone, analyticsDay(d, 18), "", nil)
		case "revoke-late":
			done(d, 18)
			record(learning.Undone, analyticsDay(d+1, 9), "", nil)
		case "carry-open":
			carry(d)
		case "carry-late":
			carry(d)
			done(d+1, 12)
		case "carry-twice":
			carry(d)
			carry(d + 1)
			done(d+2, 12)
		}
		if _, err := db.ApplyWechatLearning(t.Context(), scope.Owner, fmt.Sprintf("metric-%s-%d", scope.Project, d), analyticsDay(d, 8), func(raw []byte) ([]byte, []learning.Event, error) {
			return raw, events, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// Put the two winners after twenty other topics to catch ranking or
// repeated-task filtering applied to a page instead of the full cohort.
func checkCarryQuestions(t *testing.T, db *postgres.Store, at time.Time) {
	b := fixture(t)
	b.Project, b.app.Session.ID = "career", "chatbi-carry"
	if err := b.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	scope := learning.Scope{Owner: b.app.Session.ID, Project: b.Project}
	var events []learning.Event
	add := func(project, topic string, n int) {
		root := learning.StepRef{PlanID: "plan-" + topic, Step: 1}
		s := learning.Scope{Owner: scope.Owner, Project: project}
		step := root
		stamp := analyticsDay(9, 8)
		events = append(events, learning.Event{Scope: s, Kind: learning.Confirmed, Root: root, Step: step, Topic: topic, OccurredAt: stamp, RecordedAt: stamp, DueDate: stamp.Format(time.DateOnly)})
		for i := 0; i < n; i++ {
			moved := learning.StepRef{PlanID: fmt.Sprintf("%s-move-%d", root.PlanID, i), Step: 1}
			when := analyticsDay(9+i, 17)
			events = append(events, learning.Event{Scope: s, Kind: learning.Carried, Root: root, Step: step, Next: &moved, OccurredAt: when, RecordedAt: when, DueDate: when.AddDate(0, 0, 1).Format(time.DateOnly)})
			step = moved
		}
	}
	for i := 0; i < analytics.TableLimit; i++ {
		add(scope.Project, fmt.Sprintf("a%02d", i), 0)
	}
	add(scope.Project, "go", 2)
	add(scope.Project, "java", 2)
	add(scope.Project, "rust", 1)
	add("other", "private", 4)
	if _, err := db.ApplyWechatLearning(t.Context(), scope.Owner, "carries", at, func(raw []byte) ([]byte, []learning.Event, error) {
		return raw, events, nil
	}); err != nil {
		t.Fatal(err)
	}

	ask := func(id, question string) string {
		t.Helper()
		m := inbound(t)
		m.Client, m.ID = id, nil
		m.Items[0].Text.Text = "/learn ask " + question
		before := len(b.Pending)
		if err := b.acceptAt(t.Context(), m, at); err != nil || len(b.Pending) != before+1 {
			t.Fatal(question, err, b.Pending)
		}
		got := b.Pending[before].Text
		if strings.Contains(got, "private") {
			t.Fatal("cross-project leak", got)
		}
		return got
	}
	first := ask("top", "本月哪个主题顺延最多？")
	if !strings.Contains(first, "go | 1 | 2") || !strings.Contains(first, "java | 1 | 2") || strings.Contains(first, "rust |") || strings.Contains(first, "仅显示") {
		t.Fatal(first)
	}
	if err := b.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	narrow := ask("filter", "只看上周 Go 的")
	if !strings.Contains(narrow, "2030-04-08 至 2030-04-14") || !strings.Contains(narrow, "go | 1 | 2") || strings.Contains(narrow, "java |") {
		t.Fatal(narrow)
	}
	got := ask("repeated", "最近两周，我哪些学习任务反复顺延？")
	if !strings.Contains(got, "plan-go/1 | 1 | 2") || !strings.Contains(got, "plan-java/1 | 1 | 2") || strings.Contains(got, "rust") || strings.Contains(got, "move-") {
		t.Fatal(got)
	}
	if got = ask("no-repeat", "只看 Rust 主题"); !strings.Contains(got, "暂无顺延至少两次") {
		t.Fatal(got)
	}
	if got = ask("no-winner", "本周哪个主题顺延最多"); !strings.Contains(got, "暂无可排名") {
		t.Fatal(got)
	}
	if got = ask("zero", "只看上周 a00 的"); !strings.Contains(got, "a00 | 1 | 0") {
		t.Fatal(got)
	}
}
