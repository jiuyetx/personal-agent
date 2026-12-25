package wechat

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"personal-agent/internal/analytics"
	"personal-agent/internal/learning"
	"personal-agent/internal/planner"
	"personal-agent/internal/postgres"
)

func TestLearningWeeklyPostgres(t *testing.T) {
	ctx := t.Context()
	db, err := postgres.Open(ctx, learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	scope := learning.Scope{Owner: "weekly-reader", Project: "go"}
	other := learning.Scope{Owner: scope.Owner, Project: "java"}
	second := learning.Scope{Owner: "weekly-reader-two", Project: scope.Project}
	for _, s := range []learning.Scope{scope, second} {
		b := fixture(t)
		b.app.Session.ID, b.Project = s.Owner, s.Project
		legacy := studyPlan(s.Project, analyticsDay(8, 9), 1)
		legacy.Status = planner.Approved
		b.Plans = []planner.Run{legacy}
		if err := b.startLearning(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	seedAnalytics(t, db, scope, 0)
	seedAnalytics(t, db, other, 1)
	seedAnalytics(t, db, second, 1)
	at := analyticsDay(17, 18)
	for _, tc := range []struct {
		name string
		s    learning.Scope
		day  int
		asOf time.Time
		want analytics.Counts
	}{
		{"before closing", scope, 8, analyticsDay(8, 23), analytics.Counts{}},
		{"first midnight", scope, 8, analyticsDay(9, 0), analytics.Counts{Due: 1, Completed: 1, OnTime: 1}},
		{"late completion", scope, 8, analyticsDay(10, 10), analytics.Counts{Due: 2, Completed: 2, OnTime: 1, Late: 1}},
		{"second carry", scope, 8, analyticsDay(11, 12), analytics.Counts{Due: 3, Completed: 2, OnTime: 1, Late: 1, Carried: 1, Carries: 2}},
		{"sunday close", scope, 14, analyticsDay(15, 0), analytics.Counts{Due: 4, Completed: 4, OnTime: 2, Late: 2, Carried: 1, Carries: 2}},
		{"after sunday undo", scope, 14, at, analytics.Counts{Due: 4, Completed: 3, OnTime: 2, Late: 2, Carried: 1, Carries: 2}},
		{"same second undo", scope, 16, at, analytics.Counts{Due: 2, Completed: 1, OnTime: 1}},
		{"other project", other, 8, at, analytics.Counts{Due: 4, Completed: 2, OnTime: 1, Late: 1, Carried: 1, Carries: 1}},
		{"other owner", second, 16, at, analytics.Counts{Due: 2, Completed: 2, OnTime: 1, Late: 1, Carried: 1, Carries: 1}},
		{"empty project", learning.Scope{Owner: scope.Owner}, 8, at, analytics.Counts{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			week := analyticsDay(tc.day, 1).UTC()
			projection, err := db.LearningWeekMetrics(ctx, tc.s, week, tc.asOf)
			if err != nil || projection != tc.want {
				t.Fatalf("view = %+v, want %+v, err = %v", projection, tc.want, err)
			}
			r, err := db.LearningReport(ctx, tc.s, week, tc.asOf)
			if err != nil {
				t.Fatal(err)
			}
			got := analytics.Counts{Due: int64(r.Due), Completed: int64(r.Completed), OnTime: int64(r.OnTime), Late: int64(r.Late), Carried: int64(r.Carried), Carries: int64(r.Carries)}
			if got != projection {
				t.Fatalf("go = %+v, SQL = %+v", got, projection)
			}
		})
	}

	// Inject typed failures after the real receipt INSERT. Retries must
	// reacquire the lock and claim the same receipt in a fresh transaction.
	for _, tc := range []struct {
		code               string
		failures, attempts int
	}{
		{"40001", 1, 2},
		{"40P01", 2, 3},
		{"40001", 4, 3},
		{"23505", 1, 1},
		{"08006", 1, 1},
	} {
		t.Run(fmt.Sprintf("retry %s %d", tc.code, tc.failures), func(t *testing.T) {
			n := 0
			run := func() error {
				_, err := db.ApplyWechatLearning(ctx, scope.Owner, t.Name(), at, func(raw []byte) ([]byte, []learning.Event, error) {
					n++
					if n <= tc.failures {
						return nil, nil, fmt.Errorf("simulated: %w", &pgconn.PgError{Code: tc.code})
					}
					return raw, nil, nil
				})
				return err
			}
			err := run()
			if (err != nil) != (tc.failures >= tc.attempts) || n != tc.attempts {
				t.Fatalf("attempts=%d, err=%v", n, err)
			}
			if err == nil {
				if err = run(); err != nil || n != tc.attempts {
					t.Fatalf("receipt lost on replay: attempts=%d, err=%v", n, err)
				}
			}
		})
	}
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	n := 0
	_, err = db.ApplyWechatLearning(cancelled, scope.Owner, "cancelled", at, func(raw []byte) ([]byte, []learning.Event, error) {
		n++
		cancel()
		return nil, nil, &pgconn.PgError{Code: "40001"}
	})
	if n != 1 || !errors.Is(err, context.Canceled) {
		t.Fatal(n, err)
	}
}
