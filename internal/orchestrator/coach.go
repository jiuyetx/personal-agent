// Package orchestrator coordinates the learning coach's read-only roles.
package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"personal-agent/internal/knowledge"
	"personal-agent/internal/learning"
	"personal-agent/internal/observe"
	"personal-agent/internal/policy"
	"personal-agent/internal/quiz"
	"personal-agent/internal/reviewrag"
)

type Mode string

const (
	Fixed  Mode = "fixed"
	Single Mode = "single"
	Multi  Mode = "multi"
)

func (m Mode) Valid() bool { return m == Fixed || m == Single || m == Multi }

type Mistake struct {
	Scope                   learning.Scope
	ID, Topic, Key, Version string
	Status                  quiz.Decision
}

type Data interface {
	LearningReport(context.Context, learning.Scope, time.Time, time.Time) (learning.Report, error)
	LatestStudyMistake(context.Context, learning.Scope, time.Time) (Mistake, error)
}

type EvidenceFinder interface {
	Find(context.Context, learning.Scope, time.Time, Mistake) (reviewrag.Result, error)
}

type Request struct {
	Scope   learning.Scope
	At      time.Time
	Minutes int
	Mode    Mode
}

type Card string

const (
	Review   Card = "review"
	Practice Card = "practice"
	CatchUp  Card = "catch_up"
	Recall   Card = "recall"
	Check    Card = "check"
)

type Step struct {
	Card    Card `json:"card"`
	Minutes int  `json:"minutes"`
}

type PlannerInput struct {
	Minutes  int    `json:"minutes"`
	Cards    []Card `json:"cards"`
	Required Card   `json:"required"`
	Reason   string `json:"reason"`
	Retry    bool   `json:"retry"`
}

type Planner interface {
	Plan(context.Context, PlannerInput) ([]Step, error)
}

type Result struct {
	Trace       []TraceStep
	Mode        Mode
	At          time.Time
	Progress    learning.Report
	Mistake     Mistake
	Evidence    reviewrag.Result
	Steps       []Step
	Unavailable []string
	Calls       int
	Replanned   bool
	Fallback    bool
}

type Engine struct {
	data                                                    Data
	finder                                                  EvidenceFinder
	planner                                                 Planner
	slots                                                   chan struct{}
	readTimeout, evidenceTimeout, planTimeout, totalTimeout time.Duration
}

func New(data Data, finder EvidenceFinder, planner Planner) *Engine {
	return &Engine{data: data, finder: finder, planner: planner, slots: make(chan struct{}, 2),
		readTimeout: 3 * time.Second, evidenceTimeout: 8 * time.Second, planTimeout: 8 * time.Second, totalTimeout: 25 * time.Second}
}

type observed[T any] struct {
	data     T
	err      error
	invoked  bool
	duration time.Duration
}

func read[T any](ctx context.Context, e *Engine, budget time.Duration, f func(context.Context) (T, error)) (result observed[T]) {
	start := time.Now()
	defer func() { result.duration = time.Since(start) }()
	sub, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	select {
	case e.slots <- struct{}{}:
		defer func() { <-e.slots }()
	case <-sub.Done():
		return observed[T]{err: sub.Err()}
	}
	if sub.Err() != nil {
		return observed[T]{err: sub.Err()}
	}
	value, err := f(sub)
	if sub.Err() != nil {
		err = sub.Err()
	}
	return observed[T]{data: value, err: err, invoked: true}
}

func (e *Engine) Run(parent context.Context, r Request) (Result, error) {
	if !r.Mode.Valid() || r.Minutes < 10 || r.Minutes > 120 || r.Scope.Owner == "" || r.At.IsZero() {
		return Result{}, fmt.Errorf("无效的学习教练请求")
	}
	ctx, cancel := context.WithTimeout(parent, e.totalTimeout)
	defer cancel()
	res := Result{Mode: r.Mode, At: r.At}
	allowed := func(tool string) bool {
		return policy.Evaluate(ctx, policy.Request{
			Channel: policy.Personal, Subject: r.Scope.Owner, Owner: r.Scope.Owner,
			Tool: tool, Risk: policy.Read, Mode: policy.On,
		}).Effect == policy.Allow
	}
	var progress observed[learning.Report]
	var mistake observed[Mistake]
	var evidence observed[reviewrag.Result]
	readProgress := func() {
		progress = read(ctx, e, e.readTimeout, func(sub context.Context) (learning.Report, error) {
			if !allowed("coach.progress") {
				return learning.Report{}, errScope
			}
			report, err := observe.Measure(sub, "coach.progress", func() (learning.Report, error) { return e.data.LearningReport(sub, r.Scope, r.At, r.At) })
			if err == nil && report.Scope != r.Scope {
				err = errScope
			}
			return report, err
		})
	}
	readMistakeAndEvidence := func() {
		mistake = read(ctx, e, e.readTimeout, func(sub context.Context) (Mistake, error) {
			if !allowed("coach.quiz") {
				return Mistake{}, errScope
			}
			m, err := observe.Measure(sub, "coach.quiz", func() (Mistake, error) { return e.data.LatestStudyMistake(sub, r.Scope, r.At) })
			if err == nil && m.ID != "" && m.Scope != r.Scope {
				err = errScope
			}
			return m, err
		})
		if mistake.err == nil && mistake.data.ID != "" {
			evidence = read(ctx, e, e.evidenceTimeout, func(sub context.Context) (reviewrag.Result, error) {
				if !allowed("coach.notes") {
					return reviewrag.Result{}, errScope
				}
				return observe.Measure(sub, "coach.notes", func() (reviewrag.Result, error) { return e.finder.Find(sub, r.Scope, r.At, mistake.data) })
			})
		}
	}
	if r.Mode == Multi {
		var group sync.WaitGroup
		group.Go(readProgress)
		group.Go(readMistakeAndEvidence)
		group.Wait()
	} else {
		readProgress()
		readMistakeAndEvidence()
	}
	// Merge observations after joining both readers. The parallel branches
	// never append to a shared slice.
	res.Trace = []TraceStep{progress.trace("progress"), mistake.trace("quiz")}
	res.Trace = append(res.Trace, NoteTrace(evidence.trace("notes"), evidence.data)...)
	for _, item := range []struct {
		name   string
		called bool
		err    error
	}{
		{"学习进度", progress.invoked, progress.err}, {"错题", mistake.invoked, mistake.err}, {"笔记证据", evidence.invoked, evidence.err},
	} {
		if item.called {
			res.Calls++
		}
		if item.err != nil {
			res.Unavailable = append(res.Unavailable, item.name)
		}
	}
	if progress.err == nil {
		res.Progress = progress.data
	}
	if mistake.err == nil {
		res.Mistake = mistake.data
		if res.Mistake.ID == "" {
			res.Trace[1].Outcome = "empty"
		} else {
			res.Trace[1].Evidence = []string{res.Mistake.ID}
		}
	}
	if evidence.err == nil && evidence.invoked {
		res.Evidence = evidence.data
	}
	if evidence.invoked && evidence.data.Retried {
		res.Calls++
	}
	if parent.Err() != nil {
		return Result{Trace: res.Trace, Calls: res.Calls}, parent.Err()
	}
	// All inputs are immutable observations when they reach the planner.
	required, reason := Recall, "no_confirmed_gap"
	if res.Progress.Due > res.Progress.Completed {
		required, reason = CatchUp, "unfinished"
	}
	if res.Mistake.ID != "" {
		required, reason = Practice, "failed_quiz"
		if res.Mistake.Status == quiz.Pending {
			reason = "quiz_pending"
		}
	}
	cards := []Card{required}
	for _, c := range []Card{Recall, Check} {
		if c != required {
			cards = append(cards, c)
		}
	}
	if len(res.Evidence.Revisions) > 0 {
		cards = append(cards, Review)
	}
	input := PlannerInput{Minutes: r.Minutes, Cards: cards, Required: required, Reason: reason}
	fixed := func(outcome string) {
		start := time.Now()
		res.Steps = fixedPlan(input)
		res.Trace = append(res.Trace, TraceStep{Name: "fixed", Outcome: outcome, Duration: time.Since(start)})
	}
	if r.Mode == Fixed {
		fixed("ok")
		return res, nil
	}
	if e.planner == nil || ctx.Err() != nil {
		outcome := "not_configured"
		if ctx.Err() != nil {
			outcome = TraceOutcome(ctx.Err())
		}
		res.Trace = append(res.Trace, TraceStep{Name: "schedule", Outcome: outcome})
	} else {
		for attempt := 0; attempt < 2; attempt++ {
			input.Retry = attempt > 0
			got := read(ctx, e, e.planTimeout, func(sub context.Context) ([]Step, error) { return e.planner.Plan(sub, input) })
			name := "schedule"
			if input.Retry {
				name = "schedule_retry"
			}
			res.Trace = append(res.Trace, got.trace(name))
			if got.invoked {
				res.Calls++
				res.Replanned = input.Retry
			}
			if parent.Err() != nil {
				return Result{Trace: res.Trace, Calls: res.Calls}, parent.Err()
			}
			if got.err != nil {
				break
			}
			if validPlan(input, got.data) {
				res.Steps = got.data
				return res, nil
			}
			res.Trace[len(res.Trace)-1].Outcome = "invalid"
			if ctx.Err() != nil {
				break
			}
		}
	}
	res.Fallback = true
	fixed("fallback")
	return res, nil
}

func fixedPlan(in PlannerInput) []Step {
	first := in.Minutes * 2 / 3
	next := Check
	for _, c := range in.Cards {
		if c == Review {
			next = c
		}
	}
	return []Step{{Card: in.Required, Minutes: first}, {Card: next, Minutes: in.Minutes - first}}
}

func validPlan(in PlannerInput, steps []Step) bool {
	if len(steps) < 2 || len(steps) > 3 || steps[0].Card != in.Required {
		return false
	}
	total := 0
	seen := map[Card]bool{}
	for _, step := range steps {
		found := false
		for _, card := range in.Cards {
			if step.Card == card {
				found = true
				break
			}
		}
		if !found || seen[step.Card] || step.Minutes < 3 || step.Minutes > in.Minutes {
			return false
		}
		seen[step.Card] = true
		total += step.Minutes
	}
	return total == in.Minutes
}

func (r Result) Display() string {
	var b strings.Builder
	fmt.Fprintf(&b, "学习教练 · %s · %d 次调用\n", r.Mode, r.Calls)
	if !has(r.Unavailable, "学习进度") {
		fmt.Fprintf(&b, "本周到期 %d 项，当前完成 %d 项。\n", r.Progress.Due, r.Progress.Completed)
	}
	if r.Mistake.ID != "" {
		fmt.Fprintf(&b, "测验 %s · %s · %s。\n", r.Mistake.ID, r.Mistake.Topic, quiz.Status(r.Mistake.Status))
	}
	if len(r.Unavailable) > 0 {
		fmt.Fprintln(&b, "暂不可用："+strings.Join(r.Unavailable, "、"))
	}
	if r.Fallback {
		fmt.Fprintln(&b, "已用固定流程生成排课建议。")
	}
	if len(r.Evidence.Revisions) > 0 {
		fmt.Fprintln(&b, r.Evidence.Display())
	} else if r.Mistake.ID != "" && !has(r.Unavailable, "笔记证据") {
		fmt.Fprintln(&b, "当前项目暂无足够的复习证据。")
	}
	fmt.Fprintln(&b, "建议安排")
	for i, step := range r.Steps {
		desc := map[Card]string{Practice: "闭卷重新作答并核对评分点", CatchUp: "推进一项到期未完成任务", Recall: "闭卷复述当前主题的关键概念", Review: "对照引用笔记，写出原理和反例", Check: "记录仍不确定的问题，留待复测"}[step.Card]
		fmt.Fprintf(&b, "%d. %d 分钟 · %s\n", i+1, step.Minutes, desc)
	}
	return strings.TrimSpace(b.String())
}

func has(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// IndexFinder restricts recall to the approved project and only sends a
// versioned quiz guide to the retriever.
type IndexFinder struct{ Engine reviewrag.Engine }

func (f IndexFinder) Find(ctx context.Context, s learning.Scope, at time.Time, m Mistake) (reviewrag.Result, error) {
	g, ok := reviewrag.ForQuiz(m.Key, m.Version)
	if !ok {
		return reviewrag.Result{}, nil
	}
	r, err := f.Engine.Run(ctx, s.Project, at, g, reviewrag.Agentic)
	if err == nil && len(r.Revisions) > 0 && !f.Engine.Index.Current(s.Project, r.Revisions, time.Now()) {
		return reviewrag.Result{Retried: r.Retried, FirstDuration: r.FirstDuration}, errStale
	}
	return r, err
}

func (r Result) Revisions() []knowledge.Revision { return r.Evidence.Revisions }
