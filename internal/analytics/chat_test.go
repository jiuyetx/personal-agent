package analytics

import (
	"errors"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/learning"
)

func TestResolveProtectsLearningScope(t *testing.T) {
	at := time.Date(2030, 4, 17, 10, 0, 0, 0, time.UTC)
	scope := learning.Scope{Owner: "learner", Project: "go"}
	prior := Conversation{Scope: scope, Query: Query{Metric: OnTimeRate, Start: "2030-04-01", End: "2030-04-08", Topic: "go"}}
	for _, foreign := range []learning.Scope{{Owner: "learner", Project: "other"}, {Owner: "other", Project: "go"}, {Owner: "learner"}} {
		if _, err := Resolve("按主题拆开", foreign, &prior, at); !errors.Is(err, ErrContext) {
			t.Fatal(foreign, err)
		}
	}
	for _, bad := range []string{"只看前些天", "只看Go' OR true主题", "换成整个项目的其他数据", "按主题拆开; SELECT"} {
		if _, err := Resolve(bad, scope, &prior, at); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	got, err := Resolve("本周完成率", scope, &prior, at)
	if err != nil || got.Metric != CompletionRate || got.Topic != "" || got.Group != "" || got.Start != "2030-04-15" {
		t.Fatal(got, err)
	}
	got, err = Resolve("只看上周 Java 的", scope, &prior, at)
	if err != nil || got.Metric != OnTimeRate || got.Topic != "java" || got.Start != "2030-04-08" || prior.Query.Topic != "go" {
		t.Fatal(got, err, prior)
	}
}

func TestChineseRecentDaysMatchNumericPeriods(t *testing.T) {
	at := time.Date(2031, 6, 2, 1, 0, 0, 0, time.UTC)
	for i, digit := range []rune("一二三四五六七八九十") {
		q, err := Parse("最近"+string(digit)+"天做完了几项任务", at)
		if err != nil || q.Metric != Completed || q.Start != at.AddDate(0, 0, -i).Format(time.DateOnly) || q.End != "2031-06-03" {
			t.Fatalf("day %d: %v, %v", i+1, q, err)
		}
	}
}

func TestTableCompilationBindsRefinement(t *testing.T) {
	at := time.Date(2030, 4, 17, 10, 0, 0, 0, time.UTC)
	q := Query{Metric: Overview, Start: "2030-04-08", End: "2030-04-15", Topic: "java", Group: ByWeek}
	sql, args, err := CompileTable(learning.Scope{Owner: "owner", Project: "project-x"}, q, at)
	if err != nil || strings.Contains(sql, "java") || strings.Contains(sql, "project-x") ||
		!strings.Contains(sql, "session_id=$1 AND project=$2") || !strings.Contains(sql, "LIMIT $8") ||
		len(args) != 8 || args[5] != "java" || args[6] != "week" || args[7] != TableLimit+1 {
		t.Fatal(args, err)
	}
	q.Group = "topic; SELECT"
	if _, _, err := CompileTable(learning.Scope{Owner: "owner"}, q, at); !errors.Is(err, ErrQuery) {
		t.Fatal(err)
	}
}

func TestTablePrintsTruncationAndMetricMeaning(t *testing.T) {
	q := Query{Metric: OnTimeRate, Start: "2030-04-08", End: "2030-04-15", Group: ByTopic}
	got := q.FormatTable(Table{Truncated: true, Rows: []Row{{Label: "go", Counts: Counts{Due: 4, OnTime: 3}}}})
	for _, want := range []string{"主题 | 到期 | 按时完成率", "go | 4 | 3/4（75.0%）", "仅显示前 20 行", "原截止前"} {
		if !strings.Contains(got, want) {
			t.Fatal(got, want)
		}
	}
}

func TestCarryQuestionScopes(t *testing.T) {
	at := time.Date(2030, 3, 31, 16, 30, 0, 0, time.UTC)
	scope := learning.Scope{Owner: "owner", Project: "Go workspace"}
	ask := func(question string, previous *Conversation) Query {
		t.Helper()
		q, err := Resolve(question, scope, previous, at)
		if err != nil {
			t.Fatal(question, err)
		}
		return q
	}
	leading := ask("本月哪个主题顺延最多？", nil)
	if leading != (Query{Metric: Carries, Start: "2030-04-01", End: "2030-05-01", Group: ByTopic, CarryView: LeadingTopics}) {
		t.Fatal(leading)
	}
	prev := &Conversation{Scope: scope, Query: leading}
	narrow := ask("只看上周 Go 的", prev)
	if narrow != (Query{Metric: Carries, Start: "2030-03-25", End: "2030-04-01", Topic: "go", Group: ByTopic}) || prev.Query != leading {
		t.Fatal(narrow, prev)
	}
	if q := ask("换成上月", prev); q.CarryView != LeadingTopics || q.Start != "2030-03-01" {
		t.Fatal(q)
	}
	for _, follow := range []string{"按任务拆开", "看汇总", "换成完成率"} {
		if q := ask(follow, prev); q.CarryView != "" {
			t.Fatal(follow, q)
		}
	}

	repeated := ask("最近两周，我哪些学习任务反复顺延？", prev)
	if repeated != (Query{Metric: Carries, Start: "2030-03-19", End: "2030-04-02", Group: ByTask, CarryView: RepeatedTasks}) {
		t.Fatal(repeated)
	}
	if q := ask("近2周哪些任务反复顺延", nil); q != repeated {
		t.Fatal(q)
	}
	prev.Query = repeated
	if q := ask("只看 Go 主题", prev); q.CarryView != RepeatedTasks || q.Topic != "go" {
		t.Fatal(q)
	}
	if q := ask("上周完成率", prev); q.CarryView != "" || q.Group != "" {
		t.Fatal(q)
	}
	for _, text := range []string{"近两周哪些任务反复顺延按主题", "本月哪个主题顺延最多; SELECT", "近两周我全部项目哪些任务反复顺延", "最近两周顺延最多"} {
		if _, err := Resolve(text, scope, prev, at); err == nil {
			t.Fatal("unexpected acceptance", text)
		}
	}
	foreign := learning.Scope{Owner: "owner", Project: "other"}
	if _, err := Resolve("只看上周 Go 的", foreign, prev, at); !errors.Is(err, ErrContext) {
		t.Fatal(err)
	}
	for _, q := range []Query{repeated, leading} {
		sql, args, err := CompileTable(scope, q, at)
		if err != nil || len(args) != 8 || args[0] != scope.Owner || args[1] != scope.Project || strings.Contains(sql, scope.Project) {
			t.Fatal(sql, args, err)
		}
		if got := q.FormatTable(Table{}); !strings.Contains(got, "暂无") || strings.Contains(got, "%") {
			t.Fatal(got)
		}
		q.Metric = Due
		if _, _, err := CompileTable(scope, q, at); !errors.Is(err, ErrQuery) {
			t.Fatal(q, err)
		}
	}
	for _, v := range []CarryView{"unknown", "repeated_tasks; SELECT", LeadingTopics} {
		repeated.CarryView = v
		if _, _, err := CompileTable(scope, repeated, at); !errors.Is(err, ErrQuery) {
			t.Fatal(v, err)
		}
	}
}
