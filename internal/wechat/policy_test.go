package wechat

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/observe"
	"personal-agent/internal/planner"
	"personal-agent/internal/policy"
)

func TestPolicyDecisionSurvivesToolTransaction(t *testing.T) {
	ctx, err := observe.WithJournal(t.Context(), filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	b := fixture(t)
	send := func(i int, line string, want policy.Effect, reason string) {
		t.Helper()
		m := inbound(t)
		m.ID = json.RawMessage(fmt.Sprint(i))
		m.Items[0].Text.Text = line
		if e := b.accept(ctx, m); e != nil {
			t.Fatal(e)
		}
		record := b.Pending[len(b.Pending)-1].Trace
		if record == nil || len(record.Decisions) == 0 {
			t.Fatal("decision missing", line)
		}
		last := record.Decisions[len(record.Decisions)-1]
		if last.Effect != want || last.Reason != reason {
			t.Fatal(last)
		}
		data, _ := json.Marshal(record)
		if strings.Contains(string(data), "business-data") {
			t.Fatal("argument leaked")
		}
	}
	send(1, `/tool reminder.create {"after":"1h","text":"business-data"}`, policy.RequireApproval, "approval_required")
	send(2, "/tool approve "+b.Actions.Pending[0].ID, policy.Allow, "approved")
	send(3, "/tool business-data", policy.Deny, "unknown_tool")
	if len(b.Tasks) != 1 {
		t.Fatal("approval not applied")
	}
}

func TestPlanChecksAllGrantsBeforeMutation(t *testing.T) {
	at := time.Now()
	b := fixture(t)
	p := studyPlan("", at, 1)
	p.Reminder = at.Add(time.Hour)
	b.Plans = []planner.Run{p}
	b.Actions.Owner = "owner-of-other-ledger"
	b.planCommand("/approve "+p.ID+" both", at)
	if len(b.Tasks) > 0 || b.Plans[0].Status != planner.Draft || b.Plans[0].Archive != "" {
		t.Fatal("cross-owner approval")
	}
	b.Actions.Owner = b.toolScope().Owner
	b.Actions.Modes = map[string]policy.Mode{"plan.archive": policy.Off}
	b.planCommand("/approve "+p.ID+" both", at)
	if len(b.Tasks) > 0 || b.Plans[0].Status != planner.Draft || b.Plans[0].Archive != "" {
		t.Fatal("partial update")
	}
	delete(b.Actions.Modes, "plan.archive")
	b.planCommand("/approve "+p.ID+" both", at)
	b.Actions.Modes["plan.archive"] = policy.Off
	if _, ok := b.nextArchive(at); ok || len(b.Tasks) != 1 {
		t.Fatal("archive not reauthorized")
	}
}
