package observe

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"personal-agent/internal/policy"
)

func TestPolicyCheckpointIsBoundedAndRedacted(t *testing.T) {
	ctx, err := WithJournal(t.Context(), filepath.Join(t.TempDir(), "policy"))
	if err != nil {
		t.Fatal(err)
	}
	ctx = Start(ctx, "wechat", "", time.Now())
	var group sync.WaitGroup
	for range 64 {
		group.Go(func() {
			policy.Evaluate(ctx, policy.Request{Channel: policy.Personal, Subject: "private-owner", Owner: "private-owner", Tool: "search_notes", Risk: policy.Read, Mode: policy.On})
		})
	}
	group.Wait()
	v := Snapshot(ctx, 200)
	if len(v.Decisions) != 32 {
		t.Fatal(len(v.Decisions))
	}
	v.Decisions[0].Tool = "private-arguments"
	v.Decisions[1].Reason = "raw-error"
	v.Decisions[2].Effect = "private-effect"
	if Snapshot(ctx, 200).Decisions[0].Tool != "search_notes" {
		t.Fatal("snapshot aliases recorder")
	}
	resumed := Resume(ctx, v)
	policy.Evaluate(resumed, policy.Request{Channel: policy.Web, Subject: "private-owner", Owner: "other", Tool: "user-input", Risk: policy.Read, Mode: policy.On})
	row := Snapshot(resumed, 200)
	if len(row.Decisions) != 30 || row.Decisions[29].Reason != "identity" {
		t.Fatal(row.Decisions)
	}
	data, _ := json.Marshal(row)
	for _, word := range []string{"private", "raw-error", "user-input"} {
		if strings.Contains(string(data), word) {
			t.Fatal("leaked", word)
		}
	}
	End(resumed, nil)
	if report := Query(ctx, row.ID); !strings.Contains(report, "unknown deny (identity)") || !strings.Contains(report, "search_notes allow (read)") {
		t.Fatal(report)
	}
}
