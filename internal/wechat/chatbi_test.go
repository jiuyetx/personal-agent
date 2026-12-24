package wechat

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/planner"
	"personal-agent/internal/postgres"
)

func TestPlanTopicComesFromOwner(t *testing.T) {
	b := fixture(t)
	b.app.Session.Model = new(stubPlanner)
	m := inbound(t)
	m.Items[0].Text.Text = "/plan #Go 准备茶会"
	now := time.Now()
	if err := b.acceptAt(t.Context(), m, now); err != nil {
		t.Fatal(err)
	}
	if len(b.Plans) != 1 || b.Plans[0].Topic != "go" || b.Plans[0].Status != planner.Draft {
		t.Fatal(b.Plans)
	}
	for _, goal := range []string{"#Go", "#未标注 学习", "#../private 学习"} {
		if _, _, ok := planTopic(goal); ok {
			t.Fatalf("accepted %q", goal)
		}
	}
}

func TestChatBIPostgres(t *testing.T) {
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	b := fixture(t)
	b.app.Session.ID, b.Project = "chatbi-coach", "java"

	goPlan := studyPlan("java", analyticsDay(8, 8), 2)
	goPlan.Topic = "go"
	javaPlan := studyPlan("java", analyticsDay(9, 8), 1)
	javaPlan.Topic = "java"
	unlabeled := studyPlan("java", analyticsDay(10, 8), 1)
	thisWeek := studyPlan("java", analyticsDay(15, 8), 1)
	thisWeek.Topic = "go"
	other := studyPlan("other", analyticsDay(8, 8), 1)
	other.Topic = "other-private"
	b.Plans = []planner.Run{goPlan, javaPlan, unlabeled, thisWeek, other}
	if err := b.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	var id int
	send := func(line string, at time.Time) string {
		t.Helper()
		id++
		m := inbound(t)
		m.ID = json.RawMessage(fmt.Sprint(id))
		m.Items[0].Text.Text = line
		before := len(b.Pending)
		if err := b.acceptAt(t.Context(), m, at); err != nil {
			t.Fatal(err)
		}
		if len(b.Pending) <= before {
			t.Fatalf("no reply to %s", line)
		}
		var reply strings.Builder
		for _, row := range b.Pending[before:] {
			reply.WriteString(row.Text)
		}
		return reply.String()
	}
	for _, p := range []planner.Run{goPlan, javaPlan, unlabeled, thisWeek} {
		send("/approve "+p.ID+" track", p.Created)
	}
	send("/done "+goPlan.ID+" 1", analyticsDay(8, 12))
	send("/carry", analyticsDay(8, 13))
	carried := b.Plans[len(b.Plans)-1]
	send("/approve "+carried.ID+" track", analyticsDay(8, 14))
	send("/done "+carried.ID+" 1", analyticsDay(9, 9))
	send("/done "+unlabeled.ID+" 1", analyticsDay(10, 11))
	send("/project other", analyticsDay(8, 8))
	send("/approve "+other.ID+" track", analyticsDay(8, 8))
	send("/done "+other.ID+" 1", analyticsDay(8, 12))
	send("/project java", analyticsDay(17, 18))

	now := analyticsDay(17, 18)
	for _, tc := range []struct {
		name, first, follow, want string
	}{
		{"topic filter", "上周完成率", "只看 Go 主题", "汇总 | 2 | 2/2（100.0%）"},
		{"topic filter shorthand", "上周完成率", "只看 Go 的", "汇总 | 2 | 2/2（100.0%）"},
		{"change period", "本周完成率", "换成上周", "汇总 | 4 | 3/4（75.0%）"},
		{"change metric", "上周完成率", "换成按时完成率", "汇总 | 4 | 2/4（50.0%）"},
		{"group topic", "上周完成率", "按主题拆开", "未标注 | 1 | 1/1（100.0%）"},
		{"group day", "上周学习概览", "按天拆开", "2030-04-08 | 2 | 2/2"},
		{"group week", "本月到期任务数", "按周拆开", "2030-04-15 | 1 | 1"},
		{"group task", "上周完成任务数", "按任务拆开", goPlan.ID + "/2 | 1 | 1"},
		{"time and theme", "本月顺延次数", "只看上周 Go 的", "汇总 | 2 | 1"},
		{"change to nonexistent topic", "上周完成率", "只看 Rust 主题", "暂无已到期"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			send("/learn ask "+tc.first, now)
			got := send("/learn ask "+tc.follow, now)
			if !strings.Contains(got, tc.want) || strings.Contains(got, "other-private") {
				t.Fatalf("follow-up=%q; want %q", got, tc.want)
			}
		})
	}
	got := send("/learn ask 上周完成率，按主题拆开", now)
	if !strings.Contains(got, "go | 2 | 2/2") || !strings.Contains(got, "java | 1 | 0/1") || !strings.Contains(got, "完成率为完成数 ÷ 到期数") {
		t.Fatal(got)
	}
	send("/learn ask 只看 Go 主题", now)
	if got = send("/learn ask 看全部主题", now); !strings.Contains(got, "java | 1 | 0/1") {
		t.Fatal(got)
	}

	send("/learn ask 上周完成率", now)
	// Recreate the bot from PostgreSQL and verify a period survives midnight.
	restarted := fixture(t)
	restarted.app.Session.ID = b.app.Session.ID
	if err := restarted.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	b = restarted
	if got = send("/learn ask 只看 Go 主题", analyticsDay(22, 10)); !strings.Contains(got, "2030-04-08 至 2030-04-14") {
		t.Fatal(got)
	}
	before := *b.LearningQuery
	if got = send("/learn ask 换成前些天", now); !strings.Contains(got, "请明确") || *b.LearningQuery != before {
		t.Fatal(got, b.LearningQuery)
	}
	// A workflow write should retain the learning query.
	send("/done "+thisWeek.ID+" 1", now)
	if b.LearningQuery == nil || *b.LearningQuery != before {
		t.Fatal("lost BI state on unrelated learning write")
	}
	send("/project other", now)
	if b.LearningQuery != nil {
		t.Fatal("switch retained BI context")
	}
	restarted = fixture(t)
	restarted.app.Session.ID = b.app.Session.ID
	if err := restarted.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	b = restarted
	if b.Project != "other" || b.LearningQuery != nil {
		t.Fatal("persisted switch retained BI context")
	}
	if got = send("/learn ask 按主题拆开", now); !strings.Contains(got, "没有可继续") {
		t.Fatal(got)
	}
	if got = send("/learn ask 上周完成率，按主题拆开", now); !strings.Contains(got, "other-private | 1 | 1/1") || strings.Contains(got, "go |") {
		t.Fatal(got)
	}
	send("/project java", now)
	if got = send("/learn ask 只看 Go 主题", now); !strings.Contains(got, "没有可继续") {
		t.Fatal(got)
	}
}
