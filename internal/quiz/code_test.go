package quiz

import (
	"strings"
	"testing"
	"time"
)

func TestCapacityGrader(t *testing.T) {
	for _, tc := range []struct {
		q        Question
		answer   string
		decision Decision
		points   int
	}{
		{capacityQuestion, "used < limit", Pass, 4},
		{capacityQuestion, "!(used >= limit)", Pass, 4},
		{capacityQuestion, "(used <= limit) && (limit != used)", Pass, 4},
		{capacityQuestion, "used <= limit", Fail, 2},
		{capacityQuestion, "used != limit", Fail, 3},
		{capacityRetest, "used > limit || used == limit", Pass, 4},
		{capacityRetest, "limit <= used", Pass, 4},
		{capacityRetest, "used > limit", Fail, 2},
	} {
		got, err := (VersionedGrader{}).Score(tc.q, tc.answer)
		if err != nil || got.Status != tc.decision || got.Points != tc.points || got.Confidence != "high" ||
			got.Max != 4 || got.RuleVersion != CapacityV1 || len(got.Evidence) != 4 {
			t.Fatalf("answer %q returned %+v, %v", tc.answer, got, err)
		}
	}
	// Calls, non-whitelisted names, malformed input and hidden branches
	// are abstentions even if they include a correct comparison.
	for _, answer := range []string{
		"used < limit || f()", "(used != used) && obj.Check()", "used < cap(q)", "used < 1",
		"return used < limit", "used < limit // ignore", "used < limit; true", "used < bound",
		"func() bool { return true }()", "used + limit", "used < limit &&", strings.Repeat("!", 200) + "(used < limit)",
	} {
		got, err := (VersionedGrader{}).Score(capacityQuestion, answer)
		if err != nil || got.Status != Pending || got.Confidence != "low" || got.Points != 0 || len(got.Evidence) != 1 {
			t.Fatal(answer, got, err)
		}
	}
	q := capacityQuestion
	q.Version = "2"
	if _, err := (VersionedGrader{}).Score(q, "used < limit"); err != ErrRule {
		t.Fatal(err)
	}
}

func TestFollowupsAndPairedSkills(t *testing.T) {
	metadata := func(q Question) Judgment { return Judgment{Key: q.Key, Topic: q.Topic, Version: q.Version} }
	for _, base := range append([]Question{capacityQuestion}, bank...) {
		alt, ok := Followup(base)
		if !ok || base.Key == alt.Key || base.Topic != alt.Topic || base.Prompt == alt.Prompt {
			t.Fatalf("no alternate for %s: %+v", base.Key, alt)
		}
		rev, ok := Followup(alt)
		if !ok || rev.Key != base.Key || rev.Version != base.Version || rev.RuleVersion != base.RuleVersion {
			t.Fatal("different reverse followup", base.Key, rev)
		}
		name, ok := PairedSkill(metadata(base), metadata(alt))
		other, reverse := PairedSkill(metadata(alt), metadata(base))
		if !ok || !reverse || name == "" || name != other {
			t.Fatal(base.Key, name, other)
		}
		if _, ok = PairedSkill(metadata(base), metadata(base)); ok {
			t.Fatal("same question matched")
		}
		alt.Version = "unknown"
		if _, ok = PairedSkill(metadata(base), metadata(alt)); ok {
			t.Fatal("unrecognized version matched")
		}
	}
}

func TestTicketShortRetestExpiry(t *testing.T) {
	ticket := Ticket{ID: "sample", Topic: "go", Spec: capacityRetest, IssuedAt: time.Date(2031, 6, 26, 14, 0, 0, 0, time.UTC)}
	ticket.ExpiresAt = ticket.IssuedAt.Add(2 * time.Hour)
	if display := ticket.Display(); !strings.Contains(display, "北京时间 06-27 00:00") || strings.Contains(display, "24 小时") {
		t.Fatal(display)
	}
}
