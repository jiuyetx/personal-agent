package knowledge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/semantic"
)

type recordingScorer struct {
	docs  []semantic.Doc
	calls int
}

func (s *recordingScorer) Scores(_ context.Context, _ string, docs []semantic.Doc) ([]float64, error) {
	s.docs = append(s.docs, docs...)
	s.calls++
	return nil, nil
}

func TestReviewAuthorizationAndFreshness(t *testing.T) {
	index := Index{File: filepath.Join(t.TempDir(), "notes.ndjson")}
	at := time.Date(2030, 4, 17, 10, 0, 0, 0, time.UTC)
	live := Note{ID: "live", Project: "go", Title: "事务", Text: "事务原文", Path: "fixture.md", Version: "one", ValidFrom: "2030-04-17", ValidUntil: "2030-04-18"}
	write := func(current Note) {
		t.Helper()
		rows := []Note{current,
			{ID: "foreign", Project: "other", Title: "事务", Text: "foreign-secret", Path: "other.md"},
			{ID: "revoked", Project: "go", Title: "事务", Text: "revoked-secret", Path: "revoked.md", Revoked: true},
			{ID: "future", Project: "go", Title: "事务", Text: "future-secret", Path: "future.md", ValidFrom: "2030-04-18"},
			{ID: "expired", Project: "go", Title: "事务", Text: "expired-secret", Path: "expired.md", ValidUntil: "2030-04-17"},
			{ID: "malformed", Project: "go", Title: "事务", Text: "malformed-secret", Path: "bad.md", ValidUntil: "not-a-date"},
		}
		var content strings.Builder
		for _, row := range rows {
			if err := json.NewEncoder(&content).Encode(row); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(index.File, []byte(content.String()), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(live)
	snap, err := index.ReviewSnapshot("go", at)
	if err != nil {
		t.Fatal(err)
	}
	scorer := &recordingScorer{}
	hits, err := snap.Search(t.Context(), scorer, "事务", 3)
	if err != nil || len(hits) != 1 || hits[0].ID != "live" || len(scorer.docs) != 1 || strings.Contains(scorer.docs[0].Text, "secret") {
		t.Fatal(hits, scorer.docs, err)
	}
	rev, ok := snap.Revision("live")
	if !ok || !index.Current("go", []Revision{rev}, at) {
		t.Fatal("current source unusable")
	}
	if index.Current("go", []Revision{rev}, time.Date(2030, 4, 17, 16, 0, 0, 0, time.UTC)) {
		t.Fatal("expired at Beijing midnight")
	}
	for _, change := range []func(*Note){
		func(n *Note) { n.Revoked = true },
		func(n *Note) { n.Project = "other" },
		func(n *Note) { n.Version = "two" },
		func(n *Note) { n.Text = "replacement" },
		func(n *Note) { n.ID = "new-id" },
	} {
		revised := live
		change(&revised)
		write(revised)
		if index.Current("go", []Revision{rev}, at) {
			t.Fatal("accepted stale source", revised)
		}
	}
	snap, err = index.ReviewSnapshot("", at)
	if err != nil {
		t.Fatal(err)
	}
	hits, err = snap.Search(t.Context(), scorer, "事务", 3)
	if err != nil || len(hits) != 0 || scorer.calls != 1 {
		t.Fatal(hits, err)
	}
	if _, err := index.Read("revoked"); err == nil {
		t.Fatal("legacy read accepted a revoked note")
	}
}
