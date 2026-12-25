package wechat

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/knowledge"
	"personal-agent/internal/learning"
	"personal-agent/internal/orchestrator"
	"personal-agent/internal/planner"
)

type noAttemptsData struct{}

func (noAttemptsData) LearningReport(_ context.Context, scope learning.Scope, _, _ time.Time) (learning.Report, error) {
	return learning.Report{Scope: scope}, nil
}
func (noAttemptsData) LatestStudyMistake(context.Context, learning.Scope, time.Time) (orchestrator.Mistake, error) {
	return orchestrator.Mistake{}, nil
}

func TestCoachFallbackUsesCurrentStateAndScopedTrace(t *testing.T) {
	b := fixture(t)
	at := w12Day(18, 15)
	b.Project, b.app.Session.ID = "go", "owner"
	b.studyCoach = orchestrator.New(noAttemptsData{}, nil, nil)
	// The worker does not have plan data. A newer plan can become available
	// before the main event loop receives the model fallback.
	text, guard, proposal := b.coach(t.Context(), "/coach 45 multi", at)
	if proposal != nil || !strings.Contains(text, "已用固定流程") {
		t.Fatal(text, proposal)
	}
	own := studyPlan("go", at, 1)
	foreign := studyPlan("java", at.AddDate(0, 0, -1), 1)
	own.Status, foreign.Status = planner.Approved, planner.Approved
	own.Steps[0].Task = "OWN-TASK"
	foreign.Steps[0].Task = "FOREIGN-TASK"
	b.Plans = []planner.Run{foreign, own}
	b.queueCoach(text, "ctx", guard, proposal, at)
	if len(b.Pending) != 1 || !strings.Contains(b.Pending[0].Text, b.recommend(at)) ||
		!strings.Contains(b.Pending[0].Text, "OWN-TASK") || strings.Contains(b.Pending[0].Text, "FOREIGN") {
		t.Fatal(b.Pending)
	}
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	b = restart(t, b)
	tr := b.CoachTraces["go"]
	if tr.RunID == "" || len(tr.Steps) != 6 || tr.Steps[3].Outcome != "not_configured" ||
		tr.Steps[5].Name != "recommend" || strings.Join(tr.Steps[5].Evidence, ",") != own.ID {
		t.Fatal(tr)
	}
	raw, err := json.Marshal(tr)
	if err != nil || strings.Contains(string(raw), "TASK") || strings.Contains(string(raw), foreign.ID) {
		t.Fatal(string(raw), err)
	}
	shown, ok := b.coachControl("trace")
	if !ok || !strings.Contains(shown, tr.RunID) || !strings.Contains(shown, "recommend") || strings.Contains(shown, own.ID) {
		t.Fatal(shown)
	}
	b.Project = "java"
	if strings.Contains(b.latestCoachTrace(), tr.RunID) {
		t.Fatal("trace crossed projects")
	}
}

func TestCoachFallbackDiscardsStaleWorkers(t *testing.T) {
	for _, change := range []string{"project", "epoch", "fixed"} {
		t.Run(change, func(t *testing.T) {
			b := fixture(t)
			b.Project, b.app.Session.ID = "go", "owner"
			b.studyCoach = orchestrator.New(noAttemptsData{}, nil, nil)
			at := w12Day(18, 15)
			mode := "single"
			if change == "fixed" {
				mode = "fixed"
			}
			text, guard, proposal := b.coach(t.Context(), "/coach 45 "+mode, at)
			switch change {
			case "project":
				b.Project = "private"
			case "epoch":
				b.coachControl("off")
				b.coachControl("on")
			}
			b.queueCoach(text, "ctx", guard, proposal, at)
			got := b.Pending[0].Text
			if strings.Contains(got, "原推荐 /recommend") || (change != "fixed" && len(b.CoachTraces) != 0) ||
				change == "project" && got != staleReview || change == "epoch" && got != coachDisabled ||
				change == "fixed" && !strings.Contains(got, "建议安排") {
				t.Fatal(got, b.CoachTraces)
			}
		})
	}
}

func TestCoachFallbackCannotBypassCitationCheck(t *testing.T) {
	b := fixture(t)
	b.Project, b.app.Session.ID = "go", "owner"
	b.studyCoach = orchestrator.New(noAttemptsData{}, nil, nil)
	at := w12Day(18, 15)
	text, guard, proposal := b.coach(t.Context(), "/coach 45 multi", at)
	guard.Sources = []knowledge.Revision{{ID: "removed", Fingerprint: "old"}}
	b.queueCoach(text, "ctx", guard, proposal, at.Add(time.Minute))
	trace := b.CoachTraces["go"]
	if len(b.Pending) != 1 || b.Pending[0].Text != staleReview || !trace.At.Equal(at) || len(trace.Steps) == 0 {
		t.Fatal(trace, b.Pending)
	}
	if last := trace.Steps[len(trace.Steps)-1]; last.Name != "delivery_check" || last.Outcome != "stale" {
		t.Fatal(trace)
	}
	for _, step := range trace.Steps {
		if step.Name == "recommend" {
			t.Fatal("ran a fallback after citation check failed")
		}
	}
}
