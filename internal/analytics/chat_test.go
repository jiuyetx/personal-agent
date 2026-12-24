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
