package wechat

import (
	"context"
	"encoding/json"
	"fmt"
	"personal-agent/internal/chat"
	"personal-agent/internal/planner"
	"strings"
	"testing"
	"time"
)

type stubPlanner struct{ calls int }

func (s *stubPlanner) Complete(_ context.Context, r chat.Request) (string, error) {
	s.calls++
	switch s.calls {
	case 1:
		return `{"tool":"search_notes","query":"茶会"}`, nil
	case 2:
		if len(r.Sources) != 1 {
			return "", fmt.Errorf("missing observation")
		}
		return `{"tool":"search_memory","query":"茶会"}`, nil
	default:
		return `{"title":"茶会准备","steps":[{"task":"带蓝色杯子","minutes":15}]}`, nil
	}
}
func TestPlanConfirmationRestart(t *testing.T) {
	b := fixture(t)
	s := new(stubPlanner)
	b.app.Session.Model = s
	send := func(id int, text string) {
		m := inbound(t)
		m.ID = json.RawMessage(fmt.Sprint(id))
		m.Items[0].Text.Text = text
		if e := b.accept(t.Context(), m); e != nil {
			t.Fatal(e)
		}
		b = restart(t, b)
	}
	send(501, "根据近期情况，安排明天的茶会计划，并在上午九点提醒我")
	if len(b.Plans) != 1 || s.calls != 3 || len(b.Tasks) != 0 {
		t.Fatal(b.Plans)
	}
	p := b.Plans[0]
	if p.Status != planner.Draft || p.Reminder.In(china).Hour() != 9 || p.Archive != "" {
		t.Fatal(p)
	}
	cmd := "/approve " + p.ID + " both"
	send(502, "/approve "+p.ID)
	send(503, "/project other")
	send(504, cmd)
	if len(b.Tasks) != 0 {
		t.Fatal("accepted ambiguous or cross-project request")
	}
	send(505, "/project all")
	send(506, cmd)
	send(506, cmd)
	send(507, cmd)
	if len(b.Tasks) != 1 || b.Plans[0].Status != planner.Approved {
		t.Fatal("non-idempotent approval", b.Plans)
	}
	now := time.Now()
	doc, ok := b.nextArchive(now)
	if !ok || doc.ID != p.ID {
		t.Fatal("missing outbox")
	}
	b.completeArchive(receipt{p.ID, chat.Offline}, now)
	if e := b.save(); e != nil {
		t.Fatal(e)
	}
	b = restart(t, b)
	if _, ok = b.nextArchive(now); ok {
		t.Fatal("retry storm")
	}
	if _, ok = b.nextArchive(now.Add(time.Minute)); !ok {
		t.Fatal("lost retry")
	}
	b.completeArchive(receipt{p.ID, nil}, now.Add(time.Minute))
	if _, ok = b.nextArchive(now.Add(2 * time.Minute)); ok || len(b.Tasks) != 1 {
		t.Fatal("repeat delivery")
	}
	if report, _ := b.planCommand("/plan-info "+p.ID, now); !strings.Contains(report, "已归档") {
		t.Fatal(report)
	}
}
func TestPlanRejectExpiredAndAmbiguous(t *testing.T) {
	b := fixture(t)
	now := time.Date(2026, 12, 31, 11, 0, 0, 0, china)
	if !planTime("上午九点到下午四点提醒我", "2027-01-01").IsZero() {
		t.Fatal("two clocks")
	}
	if !planTime("九点不要提醒我", "2027-01-01").IsZero() {
		t.Fatal("negative")
	}
	if a := planTime("明天晚上八点半提醒我", "2027-01-01"); a.Hour() != 20 || a.Minute() != 30 {
		t.Fatal(a)
	}
	r := planner.Run{Document: planner.Document{ID: "1234567890ab", Date: "2027-01-01", Outline: planner.Outline{Title: "复习", Steps: []planner.Step{{Task: "读书", Minutes: 20}}}}, Status: planner.Draft, Created: now}
	b.record(r, now)
	b.planCommand("/approve "+r.ID+" both", now)
	b.planCommand("/approve "+r.ID+" archive", now.Add(25*time.Hour))
	if b.Plans[0].Status != planner.Draft {
		t.Fatal("unexpected commit")
	}
	b.planCommand("/reject "+r.ID, now)
	b.planCommand("/approve "+r.ID+" archive", now)
	if b.Plans[0].Status != planner.Rejected || b.Plans[0].Archive != "" {
		t.Fatal("rejection ignored")
	}
}
