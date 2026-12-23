package wechat

import (
	"strings"
	"testing"
	"time"

	"personal-agent/internal/planner"
)

func TestDigestSchedulesOnceAcrossRestart(t *testing.T) {
	b := fixture(t)
	b.Project = "study"
	b.Token = "bound-owner"
	day := time.Date(2027, 1, 1, 8, 30, 0, 0, china)
	if b.digestDue(day) {
		t.Fatal("digest starts disabled")
	}
	if msg, _ := b.digestCommand("/digest on 08:30 21:00", day); !strings.Contains(msg, "已开启") {
		t.Fatal(msg)
	}
	b.Project = "other"
	if b.digestDue(day.Add(-time.Second)) || !b.digestDue(day) {
		t.Fatal("morning threshold")
	}
	if e := b.save(); e != nil {
		t.Fatal(e)
	}
	b = restart(t, b)
	if b.digestDue(day.Add(time.Hour)) || len(b.Pending) != 1 || !strings.Contains(b.Pending[0].Text, "study") {
		t.Fatal(b.Pending)
	}
	if !b.digestDue(day.Add(13*time.Hour)) || b.digestDue(day.Add(14*time.Hour)) {
		t.Fatal("evening threshold")
	}
	if b.Pending[1].Token != "bound-owner" {
		t.Fatal("incorrect reply token")
	}
	b.digestCommand("/digest off", day)
	if b.digestDue(day.AddDate(0, 0, 1)) {
		t.Fatal("disable ignored")
	}
}

func TestDoneCarryAndApproval(t *testing.T) {
	b := fixture(t)
	now := time.Date(2027, 1, 1, 21, 0, 0, 0, china)
	r := planner.NewRun("", now)
	r.Date = "2027-01-01"
	r.Title = "复习 Java"
	r.Steps = []planner.Step{{Task: "梳理知识点", Minutes: 20}, {Task: "演练一次", Minutes: 30}}
	r.Status = planner.Draft
	b.record(r, now)
	cmd := "/approve " + r.ID + " track"
	if reply, _ := b.workflowCommand(cmd, now); !strings.Contains(reply, "已确认") {
		t.Fatal(reply)
	}
	for i := 0; i < 2; i++ {
		b.workflowCommand("/done "+r.ID+" 1", now.Add(time.Duration(i)*time.Minute))
	}
	if !b.Plans[0].Completed[1].Equal(now) {
		t.Fatal("completion timestamp changed")
	}
	if msg := b.dailyReport(now, true); !strings.Contains(msg, "今天完成 1 项") || !strings.Contains(msg, "/carry") {
		t.Fatal(msg)
	}
	b.workflowCommand("/carry", now)
	draft := b.Plans[1]
	if len(draft.Steps) != 1 || draft.Date != "2027-01-02" || len(b.Plans[0].Moved) != 0 {
		t.Fatal(draft)
	}
	b.workflowCommand("/done "+r.ID+" 2", now)
	if msg, _ := b.workflowCommand("/approve "+draft.ID+" track", now); !strings.Contains(msg, "原任务状态已更新") {
		t.Fatal(msg)
	}
	b.workflowCommand("/undo "+r.ID+" 2", now)
	b.workflowCommand("/approve "+draft.ID+" track", now)
	if b.Plans[0].Moved[2] != draft.ID || len(b.Tasks) != 0 || b.Plans[1].Archive != "" {
		t.Fatal(b.Plans)
	}
	if msg, _ := b.workflowCommand("/done "+r.ID+" 2", now); !strings.Contains(msg, draft.ID) {
		t.Fatal(msg)
	}
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	b = restart(t, b)
	if open, _ := b.learning(now); len(open) != 0 {
		t.Fatal(open)
	}
	if open, _ := b.learning(now.AddDate(0, 0, 1)); len(open) != 1 || open[0].Ref.Plan != draft.ID {
		t.Fatal(open)
	}
}
