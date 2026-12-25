package dataops

import (
	"errors"
	"fmt"
	"iter"
	"maps"
	"strings"
	"time"

	"personal-agent/internal/learning"
)

const (
	LateAfter    = 15 * time.Minute
	RecentWindow = 24 * time.Hour
	IntakeMaxAge = 10 * time.Minute
	BacklogGrace = 24 * time.Hour
	BacklogLimit = 3
)

var ErrIncomplete = errors.New("学习事件尚未对齐，暂停评价，补齐后会重算")

type Kind string

const (
	IndexStale        Kind = "index"
	IntakeStalled     Kind = "intake"
	EventsMissing     Kind = "missing"
	EventsLate        Kind = "late"
	DuplicateDelivery Kind = "duplicate"
	Backlog           Kind = "backlog"
)

// Endpoint is the current step from the independently saved plan state.
type Endpoint struct {
	Ref                           learning.StepRef
	CompletedAt                   time.Time
	DueDate                       string
	PlannedMinutes, ActualMinutes int
}

type Input struct {
	Scope          learning.Scope
	At, PolledAt   time.Time
	Index          IndexStatus
	Events         []learning.Event
	Endpoints      []Endpoint
	TooMany        bool
	DuplicatedKeys int
}

type Finding struct {
	Kind   Kind
	Detail string
}

type Assessment struct {
	Findings              []Finding
	Index                 IndexStatus
	PolledAt, EventAt, At time.Time
	Sequence              int64
	EventBlocked, Blocked bool
	states                map[learning.StepRef]learning.StepState
}

// Steps exposes the read-only event projection. Check EventBlocked before use.
func (a Assessment) Steps() iter.Seq[learning.StepState] {
	return maps.Values(a.states)
}

// Roots retains the original plan and step when a task has been carried.
func (a Assessment) Roots() iter.Seq2[learning.StepRef, learning.StepState] {
	return maps.All(a.states)
}

func Assess(in Input) Assessment {
	a := Assessment{Index: in.Index, PolledAt: in.PolledAt, At: in.At}
	add := func(kind Kind, detail string) { a.Findings = append(a.Findings, Finding{kind, detail}) }
	if in.Index.Problem != "" {
		add(IndexStale, in.Index.Problem)
	}
	if in.PolledAt.IsZero() || in.At.Sub(in.PolledAt) > IntakeMaxAge || in.PolledAt.After(in.At.Add(time.Minute)) {
		add(IntakeStalled, "微信采集水位尚未建立或已超过 10 分钟")
		a.EventBlocked = true
	}
	late := 0
	for _, e := range in.Events {
		if e.Scope != in.Scope || e.RecordedAt.After(in.At) || e.OccurredAt.After(in.At) {
			continue
		}
		a.Sequence = max(a.Sequence, e.Sequence)
		if e.RecordedAt.After(a.EventAt) {
			a.EventAt = e.RecordedAt
		}
		original := e.OccurredAt
		if !e.SourceAt.IsZero() && e.SourceAt.Before(original) {
			original = e.SourceAt
		}
		if e.RecordedAt.After(in.At.Add(-RecentWindow)) && e.RecordedAt.Sub(original) >= LateAfter {
			late++
		}
	}
	if late > 0 {
		add(EventsLate, fmt.Sprintf("近 24 小时有 %d 条事件迟到且已入库", late))
	}
	if in.DuplicatedKeys > 0 {
		add(DuplicateDelivery, fmt.Sprintf("近 24 小时有 %d 个学习消息编号重复投递，事件已去重", in.DuplicatedKeys))
	}
	if in.TooMany {
		add(EventsMissing, "学习事件超过单次回放容量")
		a.EventBlocked = true
	} else {
		states, err := learning.Replay(in.Events, in.Scope, in.At)
		if err != nil {
			add(EventsMissing, "学习事件链不能完整重放")
			a.EventBlocked = true
		} else {
			a.states = states
			byEndpoint := make(map[learning.StepRef]learning.StepState, len(states))
			for _, s := range states {
				byEndpoint[s.Current] = s
			}
			gaps := 0
			for _, want := range in.Endpoints {
				got, ok := byEndpoint[want.Ref]
				// Before minute tracking, the plan had a budget but its
				// confirmation event did not. Never infer it on replay.
				if !ok || !got.CompletedAt.Equal(want.CompletedAt) ||
					got.ActualMinutes != want.ActualMinutes ||
					(got.PlannedMinutes > 0 && got.PlannedMinutes != want.PlannedMinutes) ||
					got.CurrentDeadline.Add(-time.Second).Format(time.DateOnly) != want.DueDate {
					gaps++
				}
				delete(byEndpoint, want.Ref)
			}
			// Settled plans can be pruned from the snapshot. An open event
			// without any current endpoint cannot be explained by pruning.
			for _, extra := range byEndpoint {
				if extra.CompletedAt.IsZero() {
					gaps++
				}
			}
			if gaps > 0 {
				add(EventsMissing, fmt.Sprintf("%d 个步骤在计划快照与事件回放中未对齐", gaps))
				a.EventBlocked = true
			}
		}
	}
	a.Blocked = a.EventBlocked || in.Index.Problem != ""
	if !a.EventBlocked {
		open := 0
		for _, s := range a.states {
			if s.CompletedAt.IsZero() && !in.At.Before(s.CurrentDeadline.Add(BacklogGrace)) {
				open++
			}
		}
		if open >= BacklogLimit {
			add(Backlog, fmt.Sprintf("%d 项任务已超过当前截止时间至少 24 小时", open))
		}
	}
	return a
}

type Checkpoint struct {
	Active     []Kind `json:",omitempty"`
	Block      bool
	Generation int
	Revision   string
	Report     *learning.Report `json:",omitempty"`
}

// Advance emits only newly active kinds. A restored assessment builds a fresh
// report once, even if the recovered snapshot has the previous event sequence.
func Advance(old Checkpoint, a Assessment, scope learning.Scope) (Checkpoint, []Finding) {
	next := old
	next.Active = nil
	var opened []Finding
	for _, f := range a.Findings {
		next.Active = append(next.Active, f.Kind)
		present := false
		for _, k := range old.Active {
			if k == f.Kind {
				present = true
				break
			}
		}
		if !present {
			opened = append(opened, f)
		}
	}
	next.Block = a.Blocked
	if a.Blocked {
		next.Report = nil
		return next, opened
	}
	day := a.At.In(time.FixedZone("UTC+08", 8*3600)).Format(time.DateOnly)
	revision := fmt.Sprintf("%s/%d", day, a.Sequence)
	if old.Report == nil || old.Block || revision != old.Revision {
		report := learning.ReportFromStates(a.states, scope, a.At, a.At)
		next.Report = &report
		next.Generation++
		next.Revision = revision
	}
	return next, opened
}

func (a Assessment) Display(next Checkpoint) string {
	var b strings.Builder
	fmt.Fprintln(&b, "学习 DataOps")
	line := func(label string, t time.Time) {
		if t.IsZero() {
			fmt.Fprintln(&b, label+" · 尚无水位")
			return
		}
		fmt.Fprintln(&b, label+" · "+t.In(time.FixedZone("UTC+08", 8*3600)).Format(time.DateTime)+" 北京时间")
	}
	line("索引刷新", a.Index.Refreshed)
	line("微信成功采集", a.PolledAt)
	line("最近一次学习事件入库", a.EventAt)
	for _, f := range a.Findings {
		fmt.Fprintln(&b, "- "+f.Detail)
	}
	if a.Blocked {
		fmt.Fprintln(&b, "数据未齐，暂停综合学习评价。")
	} else if next.Report != nil {
		fmt.Fprintf(&b, "综合评价已就绪 · 重算 #%d\n本周到期 %d 项，完成 %d 项。\n", next.Generation, next.Report.Due, next.Report.Completed)
	}
	return strings.TrimSpace(b.String())
}
