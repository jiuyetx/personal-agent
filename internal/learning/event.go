// Package learning reconstructs learning progress from an ordered event log.
package learning

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

type EventKind string

// Actual minutes are an optional self-report for one completed step.
// Zero denotes missing data in both old events and untimed completions.
const MaxActualMinutes = 24 * 60

const (
	Imported  EventKind = "snapshot"
	Confirmed EventKind = "confirmed"
	Completed EventKind = "completed"
	Undone    EventKind = "undone"
	Carried   EventKind = "carried"
)

type Scope struct {
	Owner   string `json:"owner"`
	Project string `json:"project"`
}

type StepRef struct {
	PlanID string `json:"plan_id"`
	Step   int    `json:"step"`
}

func (r StepRef) valid() bool { return strings.TrimSpace(r.PlanID) != "" && r.Step > 0 }

// Root is the original confirmed step. Step is the step affected by the event.
// A carry moves Step to Next while preserving Root.
type Event struct {
	Scope
	Topic          string    `json:"topic,omitempty"`
	ID             string    `json:"id"`
	Sequence       int64     `json:"sequence"`
	Kind           EventKind `json:"kind"`
	Root           StepRef   `json:"root"`
	Step           StepRef   `json:"step"`
	Snapshot       *Snapshot `json:"snapshot,omitempty"`
	Next           *StepRef  `json:"next,omitempty"`
	DueDate        string    `json:"due_date,omitempty"`
	PlannedMinutes int       `json:"planned_minutes,omitempty"`
	ActualMinutes  int       `json:"actual_minutes,omitempty"`
	OccurredAt     time.Time `json:"occurred_at"`
	RecordedAt     time.Time `json:"recorded_at"`
	SourceAt       time.Time `json:"source_at,omitzero"`
}

// Snapshot records only the state observed when history collection starts.
type Snapshot struct {
	OriginalDueDate string    `json:"original_due_date,omitempty"`
	CompletedAt     time.Time `json:"completed_at,omitzero"`
}

type StepState struct {
	Topic            string
	Imported         bool
	Current          StepRef
	OriginalDeadline time.Time
	CurrentDeadline  time.Time
	CompletedAt      time.Time
	PlannedMinutes   int
	ActualMinutes    int
	OnTime           bool
	CarryCount       int
}

var beijing = time.FixedZone("UTC+08", 8*60*60)

func deadline(day string) (time.Time, error) {
	t, err := time.ParseInLocation(time.DateOnly, day, beijing)
	if err != nil {
		return time.Time{}, fmt.Errorf("到期日需为 YYYY-MM-DD：%w", err)
	}
	return t.AddDate(0, 0, 1), nil
}

func sameEvent(a, b Event) bool {
	if (a.Next == nil) != (b.Next == nil) || a.Next != nil && *a.Next != *b.Next {
		return false
	}
	if (a.Snapshot == nil) != (b.Snapshot == nil) {
		return false
	}
	if a.Snapshot != nil && (a.Snapshot.OriginalDueDate != b.Snapshot.OriginalDueDate ||
		!a.Snapshot.CompletedAt.Equal(b.Snapshot.CompletedAt)) {
		return false
	}
	a.Next, b.Next, a.Snapshot, b.Snapshot = nil, nil, nil, nil
	return a == b
}

// Replay includes only events that occurred and were recorded by asOf.
// A repeated ID with identical content is harmless. A conflicting ID is invalid.
func Replay(events []Event, scope Scope, asOf time.Time) (map[StepRef]StepState, error) {
	if strings.TrimSpace(scope.Owner) == "" || asOf.IsZero() {
		return nil, fmt.Errorf("重放需要所有者与观察时间")
	}
	var ordered []Event
	seen := make(map[string]Event)
	sequences := make(map[int64]string)
	for _, e := range events {
		if e.Scope != scope || e.OccurredAt.After(asOf) || e.RecordedAt.After(asOf) {
			continue
		}
		if strings.TrimSpace(e.ID) == "" || e.Sequence < 1 || !e.Root.valid() || !e.Step.valid() ||
			e.OccurredAt.IsZero() || e.RecordedAt.IsZero() || e.RecordedAt.Before(e.OccurredAt) {
			return nil, fmt.Errorf("学习事件 %q 缺少有效编号、步骤或时间", e.ID)
		}
		e.OccurredAt, e.RecordedAt, e.SourceAt = e.OccurredAt.UTC(), e.RecordedAt.UTC(), e.SourceAt.UTC()
		if prior, ok := seen[e.ID]; ok {
			if !sameEvent(e, prior) {
				return nil, fmt.Errorf("学习事件 %q 内容冲突", e.ID)
			}
			continue
		}
		if prior, ok := sequences[e.Sequence]; ok {
			return nil, fmt.Errorf("学习事件 %q 和 %q 使用相同序号", prior, e.ID)
		}
		seen[e.ID], sequences[e.Sequence] = e, e.ID
		ordered = append(ordered, e)
	}
	slices.SortFunc(ordered, func(a, b Event) int {
		if cmp := a.OccurredAt.Compare(b.OccurredAt); cmp != 0 {
			return cmp
		}
		// Sequence breaks ties without depending on the input file order.
		return cmp.Compare(a.Sequence, b.Sequence)
	})

	states := make(map[StepRef]StepState)
	used := make(map[StepRef]bool)
	for _, e := range ordered {
		state, exists := states[e.Root]
		if err := apply(e, &state, exists, used); err != nil {
			return nil, fmt.Errorf("学习事件 %q：%w", e.ID, err)
		}
		states[e.Root] = state
	}
	return states, nil
}

func apply(e Event, s *StepState, exists bool, used map[StepRef]bool) error {
	if e.PlannedMinutes < 0 || e.PlannedMinutes > 240 ||
		e.PlannedMinutes != 0 && e.Kind != Confirmed && e.Kind != Imported {
		return fmt.Errorf("计划分钟数无效或事件类型不符")
	}
	if e.ActualMinutes < 0 || e.ActualMinutes > MaxActualMinutes ||
		e.ActualMinutes != 0 && e.Kind != Completed && !(e.Kind == Imported && e.Snapshot != nil && !e.Snapshot.CompletedAt.IsZero()) {
		return fmt.Errorf("实际分钟数无效或缺少完成记录")
	}
	if e.Kind == Imported {
		if exists || used[e.Step] || used[e.Root] || e.Next != nil || e.Snapshot == nil ||
			e.Snapshot.CompletedAt.After(e.OccurredAt) {
			return fmt.Errorf("学习快照不合法")
		}
		due, err := deadline(e.DueDate)
		if err != nil {
			return err
		}
		var original time.Time
		if e.Snapshot.OriginalDueDate != "" {
			original, err = deadline(e.Snapshot.OriginalDueDate)
			if err != nil {
				return err
			}
			if original.After(due) {
				return fmt.Errorf("快照原到期日晚于当前到期日")
			}
		}
		*s = StepState{Topic: e.Topic, Imported: true, Current: e.Step, OriginalDeadline: original, CurrentDeadline: due,
			CompletedAt: e.Snapshot.CompletedAt, PlannedMinutes: e.PlannedMinutes, ActualMinutes: e.ActualMinutes}
		used[e.Step], used[e.Root] = true, true
		return nil
	}
	if e.Snapshot != nil {
		return fmt.Errorf("普通学习事件不能携带快照")
	}
	if e.Kind != Carried && e.Next != nil || e.Kind != Confirmed && e.Kind != Carried && e.DueDate != "" {
		return fmt.Errorf("事件包含无关的顺延步骤或到期日")
	}
	if e.Kind == Confirmed {
		if exists || used[e.Step] || e.Root != e.Step {
			return fmt.Errorf("确认事件应创建一个新的原始步骤")
		}
		due, err := deadline(e.DueDate)
		if err != nil {
			return err
		}
		*s = StepState{Topic: e.Topic, Current: e.Step, OriginalDeadline: due, CurrentDeadline: due, PlannedMinutes: e.PlannedMinutes}
		used[e.Step] = true
		return nil
	}
	if !exists || s.Current != e.Step {
		return fmt.Errorf("事件必须指向已确认的当前步骤")
	}
	switch e.Kind {
	case Completed:
		if s.CompletedAt.IsZero() {
			s.CompletedAt = e.OccurredAt
			s.ActualMinutes = e.ActualMinutes
		}
	case Undone:
		s.CompletedAt = time.Time{}
		s.ActualMinutes = 0
	case Carried:
		if !s.CompletedAt.IsZero() || e.Next == nil || !e.Next.valid() || used[*e.Next] {
			return fmt.Errorf("只能将未完成的步骤顺延到新步骤")
		}
		due, err := deadline(e.DueDate)
		if err != nil {
			return err
		}
		if !due.After(s.CurrentDeadline) {
			return fmt.Errorf("顺延后的到期日必须更晚")
		}
		s.Current, s.CurrentDeadline = *e.Next, due
		s.CarryCount++
		used[*e.Next] = true
	default:
		return fmt.Errorf("未知事件类型 %q", e.Kind)
	}
	if e.OccurredAt.Before(s.OriginalDeadline) {
		s.OnTime = !s.CompletedAt.IsZero()
	}
	return nil
}
