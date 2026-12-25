package diagnosis

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/learning"
	"personal-agent/internal/quiz"
)

func TestCompletionDecomposition(t *testing.T) {
	at := time.Date(2030, 4, 20, 18, 0, 0, 0, time.FixedZone("UTC+08", 8*3600))
	week := learning.WeekStart(at)
	type cohort struct {
		topic string
		day   int
		Counts
	}
	cases := []struct {
		name          string
		cohorts       []cohort
		previous, now Counts
		contributions Contributions
	}{
		{"roadmap", []cohort{{"go", -4, Counts{4, 5}}, {"java", -4, Counts{5, 5}}, {"go", 3, Counts{3, 6}}, {"java", 3, Counts{4, 4}}},
			Counts{9, 10}, Counts{7, 10}, Contributions{Within: -15, Mix: -5}},
		{"enter and exit", []cohort{{"go", 0, Counts{1, 2}}, {"java", -2, Counts{2, 2}}, {"go", 3, Counts{2, 2}}, {"rag", 3, Counts{1, 2}}},
			Counts{3, 4}, Counts{3, 4}, Contributions{Within: 25, Entry: 25, Exit: -50}},
		{"no baseline", []cohort{{"", 3, Counts{0, 1}}}, Counts{}, Counts{0, 1}, Contributions{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			steps := []learning.StepState{
				{Imported: true, OriginalDeadline: week.AddDate(0, 0, -2)},
				{Topic: "future", OriginalDeadline: week.AddDate(0, 0, 7), CompletedAt: at},
			}
			for _, p := range tc.cohorts {
				for i := range p.Due {
					step := learning.StepState{Topic: p.topic, OriginalDeadline: week.AddDate(0, 0, p.day), CurrentDeadline: week.AddDate(0, 0, 8)}
					if i < p.Completed {
						step.CompletedAt = at
					}
					steps = append(steps, step)
				}
			}
			r := Compare(slices.Values(steps), at)
			if r.Previous != tc.previous || r.Now != tc.now {
				t.Fatal(r.Previous, r.Now)
			}
			assertPoints := func(got, want float64) {
				t.Helper()
				if math.Abs(got-want) > .01 {
					t.Fatalf("got %v, want %v", got, want)
				}
			}
			assertPoints(r.Within, tc.contributions.Within)
			assertPoints(r.Mix, tc.contributions.Mix)
			assertPoints(r.Entry, tc.contributions.Entry)
			assertPoints(r.Exit, tc.contributions.Exit)
			if r.Comparable() {
				assertPoints(r.Total(), 100*(r.Now.rate()-r.Previous.rate()))
			} else if !strings.Contains(r.Display(), "无到期样本") {
				t.Fatal(r.Display())
			}
		})
	}
}

func TestRecommendationFitsEverySupportedBudget(t *testing.T) {
	at := time.Now()
	for _, tc := range []struct {
		name      string
		tasks     []Task
		attempts  []Attempt
		available bool
		drill     Action
	}{
		{"known fail", []Task{{Due: "2030-04-21", Minutes: 80}, {Due: "2030-04-19", Minutes: 15}},
			[]Attempt{{ID: "pending", At: at, Decision: quiz.Pending}, {ID: "fail", At: at.Add(-time.Hour), Decision: quiz.Fail}}, true, RetryQuiz},
		{"pending", []Task{{Minutes: 1}}, []Attempt{{Decision: quiz.Pending}}, true, CheckGrade},
		{"pass with no tasks", nil, []Attempt{{Decision: quiz.Pass}}, true, SelfTest},
		{"unavailable", nil, []Attempt{{Decision: quiz.Fail}}, false, SelfTest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for budget := MinMinutes; budget <= MaxMinutes; budget++ {
				r := Recommend(budget, tc.tasks, tc.attempts, tc.available)
				if r.Options[1].Blocks[0].Action != tc.drill {
					t.Fatal(r)
				}
				for _, option := range r.Options {
					used := 0
					for _, b := range option.Blocks {
						if b.Minutes <= 0 || b.Action == AdvanceTask && b.Minutes > r.Task.Minutes {
							t.Fatalf("budget %d, invalid block %+v", budget, b)
						}
						used += b.Minutes
					}
					if used != budget {
						t.Fatalf("budget %d, got %d", budget, used)
					}
				}
				if len(tc.tasks) == 2 && (r.Task.Due != "2030-04-19" || r.Attempt.ID != "fail") {
					t.Fatal(r)
				}
			}
		})
	}
}
