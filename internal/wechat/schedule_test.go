package wechat

import (
	"strings"
	"testing"
	"time"

	"personal-agent/internal/schedule"
)

func TestScheduleCommandLifecycle(t *testing.T) {
	b := fixture(t)
	now := time.Date(2030, 1, 1, 9, 0, 0, 0, china)
	send := func(id int, line string) string {
		t.Helper()
		return sendAction(t, b, id, line, now)
	}
	reply := send(1, "/schedule @daily 08:30 | 喝水")
	if !strings.Contains(reply, "已创建定时任务") || len(b.Crons) != 1 {
		t.Fatalf("create: %q crons=%d", reply, len(b.Crons))
	}
	c := b.Crons[0]
	if c.Kind != schedule.Reminder || c.Spec != "30 8 * * *" || !c.NextRunAt.Equal(time.Date(2030, 1, 2, 0, 30, 0, 0, time.UTC)) {
		t.Fatalf("unexpected task: %+v", c)
	}
	if got := send(2, "/schedule"); !strings.Contains(got, c.ID) || !strings.Contains(got, "喝水") {
		t.Fatal(got)
	}
	// A prompt task canonicalizes "in" into an absolute "once".
	if got := send(3, "/schedule run in 1h | 总结笔记"); !strings.Contains(got, "已创建定时任务") {
		t.Fatal(got)
	}
	if b.Crons[1].Kind != schedule.Prompt || !strings.HasPrefix(b.Crons[1].Spec, "once ") {
		t.Fatalf("prompt task: %+v", b.Crons[1])
	}
	// Bad expressions are rejected without touching state.
	if got := send(4, "/schedule whenever | x"); !strings.Contains(got, "时间表达式无效") {
		t.Fatal(got)
	}
	if got := send(5, "/schedule 08:30"); !strings.Contains(got, "用法") {
		t.Fatal(got)
	}
	if got := send(6, "/schedule cancel "+c.ID); !strings.Contains(got, "已取消") {
		t.Fatal(got)
	}
	if b.Crons[0].Status != schedule.Cancelled {
		t.Fatalf("status=%s", b.Crons[0].Status)
	}
	b = restart(t, b)
	if len(b.Crons) != 2 || b.Crons[0].Status != schedule.Cancelled {
		t.Fatalf("restart lost crons: %+v", b.Crons)
	}
}

func TestCronDueReminder(t *testing.T) {
	b := fixture(t)
	now := time.Date(2030, 1, 1, 9, 0, 0, 0, china)
	b.Crons = []schedule.Task{{
		ID: "abc123", Kind: schedule.Reminder, Text: "喝水", Spec: "30 8 * * *",
		NextRunAt: time.Date(2030, 1, 1, 0, 30, 0, 0, time.UTC), Status: schedule.Active,
	}}
	pending := len(b.Pending)
	if !b.cronDue(t.Context(), now) {
		t.Fatal("expected a fire")
	}
	if len(b.Pending) == pending || !strings.Contains(b.Pending[len(b.Pending)-1].Text, "喝水") {
		t.Fatalf("pending=%v", b.Pending)
	}
	// Next slot is tomorrow 08:30 Beijing.
	want := time.Date(2030, 1, 2, 0, 30, 0, 0, time.UTC)
	if !b.Crons[0].NextRunAt.Equal(want) || b.Crons[0].Runs != 1 {
		t.Fatalf("task=%+v", b.Crons[0])
	}
	// Not due again immediately.
	if b.cronDue(t.Context(), now) {
		t.Fatal("double fire")
	}
	// Paused tasks never fire.
	b.Crons[0].Status = schedule.Paused
	b.Crons[0].NextRunAt = now.Add(-time.Minute)
	if b.cronDue(t.Context(), now) {
		t.Fatal("paused fired")
	}
}
