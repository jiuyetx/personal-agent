package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/knowledge"
	"personal-agent/internal/learning"
	"personal-agent/internal/reviewrag"
)

func TestCoachTraceFailureCodes(t *testing.T) {
	for _, tc := range []struct {
		cause error
		code  string
	}{
		{chat.Busy, "busy"}, {chat.Offline, "offline"}, {chat.NotReady, "not_ready"},
		{context.Canceled, "canceled"}, {context.DeadlineExceeded, "timeout"},
		{errStale, "stale"}, {errors.New("PRIVATE"), "unavailable"},
	} {
		if got := TraceOutcome(fmt.Errorf("PRIVATE: %w", tc.cause)); got != tc.code {
			t.Errorf("got %q, want %q", got, tc.code)
		}
	}
}

func TestCoachTraceGapAndRetry(t *testing.T) {
	r := reviewrag.Result{Retried: true, FirstDuration: 11 * time.Millisecond, FirstEvidence: []string{"rule"},
		Revisions: []knowledge.Revision{{ID: "rule"}, {ID: "counter"}}}
	for _, outcome := range []string{"ok", "timeout"} {
		got := NoteTrace(TraceStep{Name: "notes", Outcome: outcome, Duration: 26 * time.Millisecond}, r)
		if len(got) != 2 || got[0].Name != "notes" || got[0].Outcome != "partial" || got[0].Duration != r.FirstDuration ||
			strings.Join(got[0].Evidence, ",") != "rule" || got[1].Name != "notes_retry" || got[1].Outcome != outcome ||
			got[1].Duration != 15*time.Millisecond {
			t.Fatal(got)
		}
		if outcome == "ok" && strings.Join(got[1].Evidence, ",") != "rule,counter" ||
			outcome == "timeout" && len(got[1].Evidence) > 0 {
			t.Fatal(got)
		}
	}
}

func TestCoachTraceRejectsWrongScopeAndRedactsFailures(t *testing.T) {
	data := fixtureData{
		progress: func(context.Context, learning.Scope) (learning.Report, error) {
			return learning.Report{Scope: learning.Scope{Owner: "PRIVATE"}, Due: 300}, nil
		},
		mistake: func(context.Context, learning.Scope) (Mistake, error) {
			return Mistake{Scope: learning.Scope{Owner: "PRIVATE"}, ID: "PRIVATE-ID"}, nil
		},
	}
	for _, code := range []string{"busy", "not_configured"} {
		var p Planner
		if code == "busy" {
			p = planFunc(func(context.Context, PlannerInput) ([]Step, error) {
				return nil, fmt.Errorf("PRIVATE: %w", chat.Busy)
			})
		}
		got, err := New(data, nil, p).Run(t.Context(), Request{Scope: ownerScope, At: time.Now(), Minutes: 45, Mode: Multi})
		if err != nil || !got.Fallback || got.Progress.Due != 0 || got.Mistake.ID != "" || got.Replanned ||
			len(got.Trace) != 5 || got.Trace[0].Outcome != "scope_mismatch" || got.Trace[1].Outcome != "scope_mismatch" ||
			got.Trace[2].Outcome != "skipped" || got.Trace[3].Outcome != code || got.Trace[4].Outcome != "fallback" {
			t.Fatal(got, err)
		}
		raw, err := json.Marshal(got)
		if err != nil || strings.Contains(string(raw), "PRIVATE") {
			t.Fatal(string(raw), err)
		}
	}
}
