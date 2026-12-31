package observe

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDecisionAndCost(t *testing.T) {
	for _, tc := range []struct {
		stage, q      string
		history, fast bool
	}{
		{"", "你好", false, true}, {"", "你好", true, false}, {"", "设计一套架构", false, false},
		{"", "23:55 过十分钟是几点？", false, false},
		{"", "把会议推迟两小时", false, false},
		{"", "What time is it in 3 hours?", false, false},
		{"rewrite", "明天提前一小时", false, true},
		{"", "what is the code?", false, false}, {"", strings.Repeat("问", 121), false, false},
		{"summarize", "", true, true}, {"rewrite", "", true, true}, {"choose", "", false, true},
		{"compose", "", false, false}, {"coach", "", false, false}, {"mail", "", false, false},
	} {
		if Fast(Decide(tc.stage, tc.q, tc.history)) != tc.fast {
			t.Fatalf("%+v", tc)
		}
	}
	t.Setenv("PA_PRIMARY_INPUT_CNY_PER_M", "2")
	t.Setenv("PA_PRIMARY_OUTPUT_CNY_PER_M", "3")
	t.Setenv("PA_FAST_INPUT_CNY_PER_M", "")
	ctx := New(t.Context(), "private", "unsafe", time.Time{})
	_, _ = Invoke(ctx, "primary", "short", 12, false, func(sub context.Context) (string, error) {
		Delta(sub, 77)
		Usage(sub, 20, 10)
		Gateway(sub, "primary", 1200, false)
		return "private", nil
	})
	_, _ = Invoke(ctx, "fast", "private", 7, false, func(sub context.Context) (string, error) {
		Failure(sub, "private")
		return "abcd", errors.New("private")
	})
	Step(ctx, "private", time.Now(), errors.New("private"), 0)
	v := Snapshot(ctx, 200)
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), "private") || !Valid(v.ID) || len(v.Calls) != 2 {
		t.Fatal(string(raw))
	}
	a, b := v.Calls[0], v.Calls[1]
	if a.Estimated || a.TTFT == 0 || a.Queue != 1200 || a.Cost == nil || math.Abs(*a.Cost-.00007) > 1e-12 || a.Input != 20 || a.Output != 10 {
		t.Fatal(a)
	}
	if !b.Estimated || b.Cost != nil || b.Input != 3 || b.Output != 2 || b.Failure != "upstream" {
		t.Fatal(b)
	}
	for input, want := range map[string]string{
		"task_plan":       "task_plan",
		"task-plan":       "task_plan",
		"suggestions":     "suggestions",
		"context_summary": "context_summary",
		"goal_plan":       "goal_plan",
		"goal-plan":       "goal_plan",
		"interest":        "interest",
		"private-label":   "context",
	} {
		if got := reasonLabel(input); got != want {
			t.Fatalf("reasonLabel(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestConcurrentLimits(t *testing.T) {
	t.Setenv("PA_MAX_MODEL_CALLS", "2")
	t.Setenv("PA_MAX_INPUT_BYTES", "8")
	ctx := New(t.Context(), "cli", "", time.Now())
	var active atomic.Int32
	var wg sync.WaitGroup
	call := func(context.Context) (string, error) { active.Add(1); return "", nil }
	for range 10 {
		wg.Go(func() {
			_, e := Invoke(ctx, "fast", "short", 3, false, call)
			if e != nil && !errors.Is(e, ErrBudget) {
				t.Error(e)
			}
			Step(ctx, "model", time.Now(), e, 0)
		})
	}
	wg.Wait()
	if active.Load() != 2 || len(Snapshot(ctx, 200).Calls) != 10 {
		t.Fatal("limit was not enforced")
	}
	if _, e := Invoke(t.Context(), "primary", "context", 9, false, call); !errors.Is(e, ErrBudget) {
		t.Fatal(e)
	}
}

func TestJournal(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	ctx, err := WithJournal(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	a := Start(ctx, "cli", "", time.Now())
	Step(a, "history", time.Now(), nil, 1)
	id := TraceID(a)
	if !strings.Contains(Query(ctx, id), "状态 0") {
		t.Fatal(Query(ctx, id))
	}
	b := Resume(ctx, Snapshot(a, 200))
	Step(b, "delivery", time.Now(), nil, 0)
	End(b, nil)
	if s := Query(ctx, ""); !strings.Contains(s, id) || !strings.Contains(s, "history") || !strings.Contains(s, "delivery") {
		t.Fatal(s)
	}
	if s := Query(ctx, "stats"); !strings.Contains(s, "最近 1 条 · 已完成 1 · 成功 1") || !strings.Contains(s, "P95") {
		t.Fatal(s)
	}
	now := time.Now().UTC()
	file := filepath.Join(dir, now.Format(filePattern))
	info, e := os.Stat(file)
	if e != nil || info.Mode().Perm() != 0600 {
		t.Fatal(e)
	}
	old := filepath.Join(dir, now.AddDate(0, 0, -7).Format(filePattern))
	if e = os.WriteFile(old, nil, 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = WithJournal(t.Context(), dir); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(old); !os.IsNotExist(e) {
		t.Fatal("expired file kept")
	}
	if err = os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err = WithJournal(t.Context(), dir); err == nil {
		t.Fatal("accepted readable directory")
	}
}

func TestResumeFiltersStaleLabels(t *testing.T) {
	ctx, err := WithJournal(t.Context(), filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	v := Record{ID: ID(), Source: "secret", Start: time.Now(), Status: 500,
		Spans: []Span{{Stage: "secret"}}, Calls: []Call{{Tier: "secret", Reason: "secret", Failure: "secret"}}}
	restored := Resume(ctx, v)
	End(restored, nil)
	text := Query(ctx, v.ID)
	if strings.Contains(text, "secret") || !strings.Contains(text, "状态 500") {
		t.Fatal(text)
	}
}
