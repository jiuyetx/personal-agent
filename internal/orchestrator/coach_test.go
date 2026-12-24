package orchestrator

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"personal-agent/internal/knowledge"
	"personal-agent/internal/learning"
	"personal-agent/internal/quiz"
	"personal-agent/internal/reviewrag"
)

type fixtureData struct {
	progress func(context.Context, learning.Scope) (learning.Report, error)
	mistake  func(context.Context, learning.Scope) (Mistake, error)
}

func (f fixtureData) LearningReport(ctx context.Context, s learning.Scope, _, _ time.Time) (learning.Report, error) {
	return f.progress(ctx, s)
}
func (f fixtureData) LatestStudyMistake(ctx context.Context, s learning.Scope, _ time.Time) (Mistake, error) {
	return f.mistake(ctx, s)
}

type notesFunc func(context.Context, learning.Scope, time.Time, Mistake) (reviewrag.Result, error)

func (f notesFunc) Find(ctx context.Context, s learning.Scope, at time.Time, m Mistake) (reviewrag.Result, error) {
	return f(ctx, s, at, m)
}

type planFunc func(context.Context, PlannerInput) ([]Step, error)

func (f planFunc) Plan(ctx context.Context, in PlannerInput) ([]Step, error) { return f(ctx, in) }

var ownerScope = learning.Scope{Owner: "coach", Project: "go"}

func TestCoachModesAndBoundedReplan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		data := fixtureData{
			progress: func(_ context.Context, s learning.Scope) (learning.Report, error) {
				time.Sleep(80 * time.Millisecond)
				return learning.Report{Scope: s, Due: 2, Completed: 1}, nil
			},
			mistake: func(_ context.Context, s learning.Scope) (Mistake, error) {
				time.Sleep(20 * time.Millisecond)
				return Mistake{Scope: s, ID: "quiz-1", Status: quiz.Fail}, nil
			},
		}
		notes := notesFunc(func(_ context.Context, _ learning.Scope, _ time.Time, _ Mistake) (reviewrag.Result, error) {
			time.Sleep(40 * time.Millisecond)
			return reviewrag.Result{Retried: true, Revisions: []knowledge.Revision{{ID: "source"}}}, nil
		})
		for _, mode := range []Mode{Fixed, Single, Multi} {
			modelCalls := 0
			e := New(data, notes, planFunc(func(_ context.Context, in PlannerInput) ([]Step, error) {
				time.Sleep(30 * time.Millisecond)
				modelCalls++
				if modelCalls == 1 {
					if in.Retry {
						t.Fatal("early retry")
					}
					return []Step{{Practice, 45}, {Card("send"), 4}}, nil
				}
				if !in.Retry {
					t.Fatal("missing retry")
				}
				return []Step{{Practice, 20}, {Review, 15}, {Check, 10}}, nil
			}))
			start := time.Now()
			got, err := e.Run(t.Context(), Request{Scope: ownerScope, At: start, Minutes: 45, Mode: mode})
			if err != nil || got.Progress.Completed != 1 || got.Mistake.ID != "quiz-1" || len(got.Revisions()) != 1 ||
				got.Fallback || got.Steps[0].Card != Practice {
				t.Fatal(got, err)
			}
			switch mode {
			case Fixed:
				if got.Calls != 4 || time.Since(start) != 140*time.Millisecond || modelCalls != 0 {
					t.Fatal(got, time.Since(start))
				}
			case Single:
				if got.Calls != 6 || time.Since(start) != 200*time.Millisecond || !got.Replanned {
					t.Fatal(got, time.Since(start))
				}
			case Multi:
				if got.Calls != 6 || time.Since(start) != 140*time.Millisecond || !got.Replanned {
					t.Fatal(got, time.Since(start))
				}
			}
		}
	})
}

func TestCoachTimeoutAndCancellationReleaseWorkers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var active atomic.Int32
		data := fixtureData{
			progress: func(ctx context.Context, _ learning.Scope) (learning.Report, error) {
				active.Add(1)
				defer active.Add(-1)
				<-ctx.Done()
				return learning.Report{}, ctx.Err()
			},
			mistake: func(_ context.Context, s learning.Scope) (Mistake, error) {
				return Mistake{Scope: s, ID: "pending", Status: quiz.Pending}, nil
			},
		}
		notes := notesFunc(func(ctx context.Context, _ learning.Scope, _ time.Time, _ Mistake) (reviewrag.Result, error) {
			active.Add(1)
			defer active.Add(-1)
			<-ctx.Done()
			return reviewrag.Result{}, ctx.Err()
		})
		e := New(data, notes, planFunc(func(ctx context.Context, _ PlannerInput) ([]Step, error) {
			active.Add(1)
			defer active.Add(-1)
			<-ctx.Done()
			return nil, ctx.Err()
		}))
		e.readTimeout, e.evidenceTimeout, e.planTimeout = 20*time.Millisecond, 50*time.Millisecond, 30*time.Millisecond
		begin := time.Now()
		req := Request{Scope: ownerScope, At: begin, Minutes: 45, Mode: Multi}
		res, err := e.Run(t.Context(), req)
		if err != nil || !res.Fallback || len(res.Unavailable) != 2 || res.Mistake.ID != "pending" || active.Load() != 0 ||
			len(e.slots) != 0 || time.Since(begin) != 80*time.Millisecond {
			t.Fatal(res, err, time.Since(begin), active.Load())
		}

		parent, cancel := context.WithCancel(t.Context())
		defer cancel()
		stopped := make(chan error, 1)
		go func() { _, err := e.Run(parent, req); stopped <- err }()
		synctest.Wait()
		if active.Load() != 2 {
			t.Fatal("expected two active readers", active.Load())
		}
		cancel()
		if err := <-stopped; err != context.Canceled || active.Load() != 0 || len(e.slots) != 0 {
			t.Fatal(err, active.Load())
		}
	})
}
