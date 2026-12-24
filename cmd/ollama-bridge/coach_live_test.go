package main

import (
	"context"
	"errors"
	"math"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/knowledge"
	"personal-agent/internal/learning"
	"personal-agent/internal/orchestrator"
	"personal-agent/internal/quiz"
	"personal-agent/internal/reviewrag"
)

func p95(d []time.Duration) time.Duration {
	slices.Sort(d)
	return d[int(math.Ceil(float64(len(d))*.95))-1]
}

func TestW8Live(t *testing.T) {
	if os.Getenv("PA_W8_LIVE") != "1" {
		t.Skip("requires the local Ollama Qwen model")
	}
	cfg := config{Peer: "127.0.0.1", Key: "test-only", Model: "qwen3.6:35b"}
	const local = "http://127.0.0.1:11434"
	startGateway := func(q *admission) chat.Bridge {
		s := httptest.NewServer(gatewayWithAdmission(cfg, local, "", q))
		t.Cleanup(s.Close)
		return chat.Bridge{URL: s.URL, Key: cfg.Key}
	}
	queued := startGateway(newAdmission(chatWaitingSlots, chatWait))
	for i := 0; i < 3; i++ {
		reply, err := queued.Complete(t.Context(), chat.Request{Question: "只输出 OK 两个英文字母"})
		if err != nil || strings.TrimSpace(reply) != "OK" {
			t.Fatal("warm-up failed", reply, err)
		}
	}
	t.Run("paired_gateway", func(t *testing.T) {
		for _, cfg := range []struct {
			name  string
			model chat.Bridge
		}{{"old-immediate-rejection", startGateway(newAdmission(0, 0))}, {"bounded-wait", queued}} {
			var latencies []time.Duration
			good, busy, other := 0, 0, 0
			for i := 0; i < 15; i++ {
				type observation struct {
					d   time.Duration
					ok  bool
					err error
				}
				result := make(chan observation, 2)
				start := make(chan struct{})
				var ready sync.WaitGroup
				for j := 0; j < 2; j++ {
					ready.Add(1)
					go func() {
						ready.Done()
						<-start
						began := time.Now()
						text, err := cfg.model.Complete(t.Context(), chat.Request{Question: "只输出 OK 两个英文字母"})
						result <- observation{time.Since(began), strings.TrimSpace(text) == "OK" && err == nil, err}
					}()
				}
				ready.Wait()
				close(start)
				for j := 0; j < 2; j++ {
					r := <-result
					latencies = append(latencies, r.d)
					switch {
					case r.ok:
						good++
					case errors.Is(r.err, chat.Busy):
						busy++
					default:
						other++
					}
				}
			}
			t.Logf("%s good=%d/30 busy=%d other=%d p95_all=%s", cfg.name, good, busy, other, p95(latencies))
			if cfg.name == "old-immediate-rejection" && busy == 0 {
				t.Error("baseline did not reproduce 429")
			}
			if cfg.name == "bounded-wait" && good < 27 {
				t.Error("bounded admission missed target")
			}
		}
	})
	t.Run("coach_modes", func(t *testing.T) {
		for _, mode := range []orchestrator.Mode{orchestrator.Fixed, orchestrator.Single, orchestrator.Multi} {
			var times []time.Duration
			pass, fallback, replan, calls, refs := 0, 0, 0, 0, 0
			for i := 0; i < 12; i++ {
				fixture := coachBenchData{kind: i % 4}
				e := orchestrator.New(fixture, fixture, orchestrator.ModelPlanner{Model: queued})
				start := time.Now()
				r, err := e.Run(t.Context(), orchestrator.Request{Mode: mode, Scope: learning.Scope{Owner: "fixture", Project: "go"}, At: start, Minutes: 45})
				times = append(times, time.Since(start))
				required := []orchestrator.Card{orchestrator.Practice, orchestrator.CatchUp, orchestrator.Recall, orchestrator.Practice}[fixture.kind]
				targetRefs := 0
				if fixture.kind == 0 {
					targetRefs = 2
				}
				var sum int
				for _, p := range r.Steps {
					sum += p.Minutes
				}
				if err == nil && sum == 45 && len(r.Steps) > 0 && r.Steps[0].Card == required && len(r.Revisions()) == targetRefs && len(r.Unavailable) == 0 {
					pass++
				}
				if r.Fallback {
					fallback++
				}
				if r.Replanned {
					replan++
				}
				calls += r.Calls
				refs += len(r.Revisions())
			}
			t.Logf("%s pass=%d/12 refs=%d/6 fallback=%d replan=%d calls=%d p95=%s", mode, pass, refs, fallback, replan, calls, p95(times))
			if pass < 11 {
				t.Errorf("%s missed correctness target", mode)
			}
		}
	})
}

type coachBenchData struct{ kind int }

func delay(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
func (f coachBenchData) LearningReport(ctx context.Context, s learning.Scope, _, _ time.Time) (learning.Report, error) {
	r := learning.Report{Scope: s, Due: 4, Completed: 4}
	if f.kind == 1 {
		r.Completed = 1
	}
	return r, delay(ctx, 120*time.Millisecond)
}
func (f coachBenchData) LatestStudyMistake(ctx context.Context, s learning.Scope, _ time.Time) (orchestrator.Mistake, error) {
	r := orchestrator.Mistake{Scope: s}
	if f.kind == 0 {
		r.ID, r.Topic, r.Status = "wrong", "go", quiz.Fail
	}
	if f.kind == 3 {
		r.ID, r.Topic, r.Status = "pending", "go", quiz.Pending
	}
	return r, delay(ctx, 30*time.Millisecond)
}
func (f coachBenchData) Find(ctx context.Context, _ learning.Scope, _ time.Time, _ orchestrator.Mistake) (reviewrag.Result, error) {
	r := reviewrag.Result{}
	if f.kind == 0 {
		r.Revisions = []knowledge.Revision{{ID: "origin"}, {ID: "example"}}
	}
	return r, delay(ctx, 100*time.Millisecond)
}
