package dataops

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/learning"
)

func TestIndexWatermarkUsesProducerTimeAndContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.jsonl")
	at := time.Date(2030, 4, 17, 10, 0, 0, 0, time.UTC)
	content := []byte("fixture")
	if err := os.WriteFile(path, content, 0600); err != nil {
		t.Fatal(err)
	}
	if got := InspectIndex(path, at); got.Problem == "" {
		t.Fatal("mtime inferred as producer watermark")
	}
	write := func(stamp time.Time, hash string) {
		raw, err := json.Marshal(IndexWatermark{Refreshed: stamp, SHA256: hash})
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path+".watermark.json", raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(content))
	write(at.Add(-48*time.Hour), digest)
	if got := InspectIndex(path, at); !strings.Contains(got.Problem, "36 小时") {
		t.Fatal(got)
	}
	write(at.Add(-time.Hour), strings.Repeat("a", 64))
	if got := InspectIndex(path, at); !strings.Contains(got.Problem, "还未同步") {
		t.Fatal(got)
	}
	write(at.Add(-time.Hour), digest)
	if got := InspectIndex(path, at); got.Problem != "" {
		t.Fatal(got)
	}
}

func TestAssessmentRecoveryAndDedup(t *testing.T) {
	zone := time.FixedZone("UTC+08", 8*3600)
	at := time.Date(2030, 4, 17, 12, 0, 0, 0, zone)
	scope := learning.Scope{Owner: "owner", Project: "go"}
	in := Input{Scope: scope, At: at, PolledAt: at, Index: IndexStatus{IndexWatermark: IndexWatermark{Refreshed: at}}}
	for i := 1; i <= 4; i++ {
		ref := learning.StepRef{PlanID: "plan", Step: i}
		stamp := at.AddDate(0, 0, -4)
		in.Events = append(in.Events, learning.Event{Scope: scope, ID: fmt.Sprintf("confirm%d", i), Sequence: int64(i),
			Kind: learning.Confirmed, Root: ref, Step: ref, DueDate: "2030-04-14", OccurredAt: stamp, RecordedAt: stamp})
		in.Endpoints = append(in.Endpoints, Endpoint{Ref: ref, DueDate: "2030-04-14"})
	}
	a := Assess(in)
	initial, opened := Advance(Checkpoint{}, a, scope)
	if a.Blocked || len(opened) != 1 || opened[0].Kind != Backlog || initial.Generation != 1 {
		t.Fatal(a, opened, initial)
	}
	if next, opened := Advance(initial, a, scope); len(opened) != 0 || next.Generation != 1 {
		t.Fatal(next, opened)
	}

	in.Endpoints[0].CompletedAt = at.Add(-time.Hour)
	a = Assess(in)
	held, opened := Advance(initial, a, scope)
	if !a.EventBlocked || held.Report != nil || len(opened) != 1 || opened[0].Kind != EventsMissing || len(a.Findings) != 1 {
		t.Fatal(a, held, opened)
	}
	ref := in.Endpoints[0].Ref
	in.Events = append(in.Events, learning.Event{Scope: scope, ID: "late", Sequence: 5, Kind: learning.Completed,
		Root: ref, Step: ref, OccurredAt: in.Endpoints[0].CompletedAt, RecordedAt: at})
	in.DuplicatedKeys = 1
	a = Assess(in)
	recovered, opened := Advance(held, a, scope)
	if a.Blocked || recovered.Generation != 2 || recovered.Report == nil || len(opened) != 3 {
		t.Fatal(a, recovered, opened)
	}
	if next, again := Advance(recovered, a, scope); next.Generation != 2 || len(again) != 0 {
		t.Fatal(next, again)
	}

	in.Index.Problem = "未刷新"
	in.PolledAt = at.Add(-11 * time.Minute)
	a = Assess(in)
	if !a.Blocked || !a.EventBlocked {
		t.Fatal(a)
	}
	for _, f := range a.Findings {
		if f.Kind == Backlog {
			t.Fatal("incomplete events became backlog")
		}
	}
}
