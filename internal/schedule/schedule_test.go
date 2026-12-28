package schedule

import (
	"strings"
	"testing"
	"time"
)

var base = time.Date(2026, 1, 5, 8, 0, 0, 0, China) // Monday

func mustParse(t *testing.T, when string, now time.Time) Schedule {
	t.Helper()
	s, err := Parse(when, now)
	if err != nil {
		t.Fatalf("Parse(%q): %v", when, err)
	}
	return s
}

func TestParseForms(t *testing.T) {
	s := mustParse(t, "in 30m", base)
	if !s.Once.Equal(base.Add(30 * time.Minute)) {
		t.Fatal(s.Once)
	}
	if got := s.String(); got != "once 2026-01-05 08:30" {
		t.Fatal(got)
	}
	s = mustParse(t, "once 2026-01-06 09:30", base)
	if !s.Once.Equal(time.Date(2026, 1, 6, 9, 30, 0, 0, China)) {
		t.Fatal(s.Once)
	}
	s = mustParse(t, "every 2h", base)
	if s.Every != 2*time.Hour || s.String() != "every 2h0m0s" {
		t.Fatal(s.Every, s.String())
	}
	for _, tc := range []struct{ in, want string }{
		{"@hourly", "0 * * * *"},
		{"@daily 08:30", "30 8 * * *"},
		{"@weekdays 08:30", "30 8 * * mon-fri"},
		{"@weekly mon,wed 18:00", "0 18 * * mon,wed"},
		{"@monthly 1 09:00", "0 9 1 * *"},
	} {
		s = mustParse(t, tc.in, base)
		if s.Cron != tc.want {
			t.Fatalf("%s -> %s", tc.in, s.Cron)
		}
	}
	if _, err := Parse("every 30s", base); err == nil {
		t.Fatal("sub-minute interval accepted")
	}
	if _, err := Parse("0 9 * *", base); err == nil {
		t.Fatal("four-field cron accepted")
	}
	if _, err := Parse("61 * * * *", base); err == nil {
		t.Fatal("out-of-range minute accepted")
	}
	if _, err := Parse("@daily 25:00", base); err == nil {
		t.Fatal("bad alias clock accepted")
	}
}

func TestFirstAndNext(t *testing.T) {
	// once
	s := mustParse(t, "once 2026-01-05 09:00", base)
	at, ok := s.First(base)
	if !ok || !at.Equal(time.Date(2026, 1, 5, 9, 0, 0, 0, China)) {
		t.Fatal(at, ok)
	}
	if _, ok = s.Next(at, base); ok {
		t.Fatal("once repeated")
	}
	if _, ok = mustParse(t, "once 2026-01-05 07:00", base).First(base); ok {
		t.Fatal("past once fired")
	}

	// every
	s = mustParse(t, "every 30m", base)
	first, _ := s.First(base)
	if !first.Equal(base.Add(30 * time.Minute)) {
		t.Fatal(first)
	}
	next, _ := s.Next(first, first)
	if !next.Equal(first.Add(30 * time.Minute)) {
		t.Fatal(next)
	}
	// Downtime catch-up: fireAt two hours stale, now far ahead.
	stale := base.Add(30 * time.Minute)
	now := base.Add(3 * time.Hour)
	next, _ = s.Next(stale, now)
	if !next.After(now) {
		t.Fatal("interval did not catch up", next, now)
	}

	// cron daily 09:30
	s = mustParse(t, "30 9 * * *", base)
	at, ok = s.First(base)
	if !ok || !at.Equal(time.Date(2026, 1, 5, 9, 30, 0, 0, China)) {
		t.Fatal(at, ok)
	}
	next, ok = s.Next(at, at)
	if !ok || !next.Equal(time.Date(2026, 1, 6, 9, 30, 0, 0, China)) {
		t.Fatal(next, ok)
	}

	// weekdays only: Monday 2026-01-05 -> Friday same week
	s = mustParse(t, "0 18 * * mon-fri", base)
	at, _ = s.First(base)
	if at.Weekday() != time.Monday || at.Hour() != 18 {
		t.Fatal(at)
	}
	next, _ = s.Next(at, at)
	if next.Weekday() != time.Tuesday {
		t.Fatal(next)
	}

	// monthly 1st: Jan 5 -> Feb 1
	s = mustParse(t, "0 9 1 * *", base)
	next, ok = s.First(base)
	if !ok || next.Day() != 1 || next.Month() != time.February {
		t.Fatal(next)
	}

	// impossible date never matches within horizon
	s = mustParse(t, "0 9 31 2 *", base)
	if _, ok = s.First(base); ok {
		t.Fatal("Feb 31 matched")
	}
}

func TestCronFields(t *testing.T) {
	// */15 minutes at minute 0 of every hour
	s := mustParse(t, "*/15 * * * *", base)
	at, _ := s.First(base)
	if at.Minute()%15 != 0 || at.Before(base) {
		t.Fatal(at)
	}
	// list + range + step
	s = mustParse(t, "0 9-17/2 * * mon,wed,fri", base)
	at, _ = s.First(base)
	if at.Hour()%2 != 1 || at.Hour() < 9 || at.Hour() > 17 {
		t.Fatal(at)
	}
	// dom/dow OR semantics: 1st OR Monday
	s = mustParse(t, "0 12 1 * mon", base)
	at, _ = s.First(base)
	if !(at.Day() == 1 || at.Weekday() == time.Monday) {
		t.Fatal(at)
	}
	// month names
	s = mustParse(t, "0 0 1 jan,jun *", base)
	at, _ = s.First(base)
	if at.Month() != time.June {
		t.Fatal(at)
	}
	if !strings.HasPrefix(s.String(), "0 0 1 jan,jun *") && s.Cron != "0 0 1 jan,jun *" {
		t.Fatal(s.Cron)
	}
}

func TestStoredRoundTrip(t *testing.T) {
	for _, when := range []string{"in 45m", "every 90m", "once 2026-03-01 07:15", "@daily 06:30", "15 3 * * sun", "0 12 1 * mon"} {
		s := mustParse(t, when, base)
		canon := s.String()
		again, err := ParseStored(canon)
		if err != nil {
			t.Fatalf("%s -> %s: %v", when, canon, err)
		}
		s2 := again
		s2.Loc = s.Loc
		f1, ok1 := s.First(base)
		f2, ok2 := s2.First(base)
		if ok1 != ok2 || (ok1 && !f1.Equal(f2)) {
			t.Fatalf("%s: %v/%v vs %v/%v", canon, f1, ok1, f2, ok2)
		}
	}
}
