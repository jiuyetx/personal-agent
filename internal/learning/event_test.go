package learning

import (
	"slices"
	"strings"
	"testing"
	"time"
)

var testScope = Scope{Owner: "local", Project: "go"}

func instant(day, hour int) time.Time {
	return time.Date(2026, time.December, day, hour, 0, 0, 0, beijing)
}

func testEvent(id string, seq int64, kind EventKind, at time.Time) Event {
	root := StepRef{PlanID: "original", Step: 1}
	return Event{Scope: testScope, ID: id, Sequence: seq, Kind: kind, Root: root, Step: root, OccurredAt: at, RecordedAt: at}
}

func TestReplay(t *testing.T) {
	confirm := testEvent("confirm", 1, Confirmed, instant(14, 9))
	confirm.DueDate = "2026-12-16"
	done := testEvent("done", 2, Completed, instant(15, 19))
	undo := testEvent("undo", 3, Undone, done.OccurredAt)
	carry := testEvent("carry", 4, Carried, instant(17, 9))
	carry.Next = &StepRef{PlanID: "tomorrow", Step: 2}
	carry.DueDate = "2026-12-18"
	carryAgain := testEvent("carry-again", 5, Carried, instant(19, 9))
	carryAgain.Step, carryAgain.Next, carryAgain.DueDate = *carry.Next, &StepRef{PlanID: "next-week", Step: 3}, "2026-12-21"
	redone := testEvent("redone", 6, Completed, instant(21, 18))
	redone.Step = *carryAgain.Next
	recordedLater := redone
	recordedLater.RecordedAt = instant(22, 9)

	otherOwner := undo
	otherOwner.Owner = "other"
	otherProject := undo
	otherProject.Project = "java"
	repeatedCarry := carry
	nextCopy := *carry.Next
	repeatedCarry.Next = &nextCopy
	repeatedCarry.OccurredAt = repeatedCarry.OccurredAt.UTC()

	for _, tc := range []struct {
		name      string
		events    []Event
		asOf      time.Time
		completed time.Time
		onTime    bool
		carries   int
	}{
		{"完成", []Event{confirm, done}, instant(17, 0), done.OccurredAt, true, 0},
		{"同秒撤销按序号重放", []Event{undo, done, confirm}, instant(17, 0), time.Time{}, false, 0},
		{"截止后撤销保留历史按时记录", []Event{confirm, done, testEvent("late-undo", 3, Undone, instant(17, 0))}, instant(17, 0), time.Time{}, true, 0},
		{"已完成事件重复投递", []Event{confirm, done, done, otherOwner, otherProject}, instant(17, 0), done.OccurredAt, true, 0},
		{"顺延事件重复且输入乱序", []Event{redone, carryAgain, carry, repeatedCarry, undo, confirm, done}, instant(23, 0), redone.OccurredAt, false, 2},
		{"超过观察时点才记录", []Event{confirm, done, undo, carry, carryAgain, recordedLater}, instant(22, 0), time.Time{}, false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := slices.Clone(tc.events)
			states, err := Replay(tc.events, testScope, tc.asOf)
			if err != nil {
				t.Fatal(err)
			}
			got := states[confirm.Root]
			if len(states) != 1 || got.CarryCount != tc.carries || got.OnTime != tc.onTime ||
				!got.CompletedAt.Equal(tc.completed) || !got.OriginalDeadline.Equal(instant(17, 0)) {
				t.Fatalf("state = %+v, total = %d", got, len(states))
			}
			if tc.carries == 2 && got.Current != *carryAgain.Next {
				t.Errorf("current = %+v", got.Current)
			}
			if !slices.Equal(tc.events, before) {
				t.Fatal("input reordered")
			}
		})
	}
}

func TestReplayRejectsConflicts(t *testing.T) {
	c := testEvent("confirm", 1, Confirmed, instant(14, 9))
	c.DueDate = "2026-12-16"
	d := testEvent("done", 2, Completed, instant(15, 9))
	differentPayload := d
	differentPayload.Kind = Undone
	sameSequence := d
	sameSequence.ID = "other-event"
	carry := testEvent("carry", 3, Carried, instant(16, 9))
	carry.Next = &StepRef{PlanID: "next", Step: 1}
	carry.DueDate = "2026-12-17"
	for _, tc := range []struct {
		name, message string
		events        []Event
	}{
		{"missing confirmation", "已确认的当前步骤", []Event{d}},
		{"duplicate ID", "内容冲突", []Event{c, d, differentPayload}},
		{"duplicate sequence", "相同序号", []Event{c, d, sameSequence}},
		{"completed carry", "未完成", []Event{c, d, carry}},
		{"stale original step", "已确认的当前步骤", []Event{c, carry, testEvent("stale", 4, Completed, instant(17, 9))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Replay(tc.events, testScope, instant(23, 0)); err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("error = %v, want %s", err, tc.message)
			}
		})
	}
}

func TestWeeklyReportDeadlineAndCohort(t *testing.T) {
	c := testEvent("confirm", 1, Confirmed, instant(14, 9))
	c.DueDate = "2026-12-20" // Sunday in Beijing.
	carry := testEvent("carry", 2, Carried, instant(21, 0))
	carry.Next = &StepRef{PlanID: "next-week", Step: 1}
	carry.DueDate = "2026-12-22"
	d := testEvent("done", 3, Completed, instant(21, 1))
	d.Step = *carry.Next
	events := []Event{c, carry, d}
	for _, tc := range []struct {
		name                       string
		week, asOf                 time.Time
		due, complete, late, moves int
	}{
		{"week of original due date", instant(20, 20), instant(23, 0), 1, 1, 1, 1},
		{"next week does not count the carried copy", instant(21, 0), instant(23, 0), 0, 0, 0, 0},
		{"Sunday is still open", instant(20, 22), instant(20, 23), 0, 0, 0, 0},
		{"Monday midnight closes Sunday", instant(20, 22), instant(21, 0), 1, 0, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := WeeklyReport(events, testScope, tc.week, tc.asOf)
			if err != nil {
				t.Fatal(err)
			}
			if r.Due != tc.due || r.Completed != tc.complete || r.Late != tc.late || r.Carries != tc.moves || r.OnTime != 0 {
				t.Fatal(r)
			}
			if tc.due == 0 && !strings.Contains(r.String(), "暂无数据") {
				t.Fatal(r.String())
			}
		})
	}
}

func TestWeeklyMinutes(t *testing.T) {
	c := testEvent("confirm", 1, Confirmed, instant(14, 9))
	c.DueDate, c.PlannedMinutes = "2026-12-14", 20
	d := testEvent("done", 2, Completed, instant(14, 10))
	d.ActualMinutes = 31
	undo := testEvent("undo", 3, Undone, instant(15, 9))
	carry := testEvent("carry", 4, Carried, instant(16, 9))
	carry.Next, carry.DueDate = &StepRef{PlanID: "next-week", Step: 3}, "2026-12-21"
	redone := testEvent("redone", 5, Completed, instant(21, 9))
	redone.Step, redone.ActualMinutes = *carry.Next, 16
	redone.RecordedAt = instant(21, 11)
	legacy := testEvent("old", 6, Confirmed, instant(14, 9))
	legacy.DueDate = c.DueDate
	legacy.Step.Step, legacy.Root.Step = 2, 2
	untimed := testEvent("untimed", 7, Completed, instant(14, 10))
	untimed.Step, untimed.Root = legacy.Step, legacy.Root
	events := []Event{redone, d, c, d, carry, undo, legacy, untimed}
	for _, tc := range []struct {
		at     time.Time
		actual int
		msg    string
	}{
		{instant(15, 0), 31, "实际用时已记录 31 分钟（1/2 项，其余未知）"},
		{instant(15, 9), 0, "实际用时未知"},
		{instant(21, 10), 0, "实际用时未知"},
		{instant(21, 11), 16, "实际用时已记录 16 分钟（1/2 项，其余未知）"},
	} {
		r, err := WeeklyReport(events, testScope, instant(14, 9), tc.at)
		if err != nil || r.PlannedCount != 1 || r.PlannedMinutes != 20 || r.ActualMinutes != tc.actual ||
			r.TimedCount != min(tc.actual, 1) || !strings.Contains(r.String(), tc.msg) ||
			!strings.Contains(r.String(), "计划用时已记录 20 分钟（1/2 项，其余未知）") {
			t.Fatalf("as of %s: %+v, err=%v", tc.at, r, err)
		}
	}
	otherWeek, err := WeeklyReport(events, testScope, instant(21, 9), instant(23, 9))
	if err != nil || otherWeek.PlannedCount != 0 || otherWeek.TimedCount != 0 {
		t.Fatal(otherWeek, err)
	}
	for _, invalid := range []struct {
		event           Event
		planned, actual int
	}{
		{c, -1, 0}, {c, 241, 0}, {c, 20, 12},
		{d, 20, 0}, {d, 0, -1}, {d, 0, MaxActualMinutes + 1}, {undo, 0, 9},
	} {
		input := []Event{c, d, undo}
		bad := &input[invalid.event.Sequence-1]
		bad.PlannedMinutes, bad.ActualMinutes = invalid.planned, invalid.actual
		if _, err := Replay(input, testScope, instant(16, 0)); err == nil {
			t.Errorf("accepted invalid event %+v", *bad)
		}
	}
}
