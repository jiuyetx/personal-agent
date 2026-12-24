package reviewrag

import (
	"context"
	"strings"
	"testing"

	"personal-agent/internal/knowledge"
	"personal-agent/internal/semantic"
)

type searchCounter struct {
	queries []string
}

func (s *searchCounter) Scores(_ context.Context, q string, _ []semantic.Doc) ([]float64, error) {
	s.queries = append(s.queries, q)
	return nil, nil
}

func TestBoundedGapDrivenRetry(t *testing.T) {
	i := knowledge.Index{File: "../../testdata/w7-review.ndjson"}
	g, _ := ForQuiz("go-cancel", "1")
	rec := &searchCounter{}
	r, err := (Engine{Index: i, Scorer: rec}).Run(t.Context(), "go", sampleAt, g, Agentic)
	if err != nil || !r.Retried || len(rec.queries) != 2 || rec.queries[1] != g.Counterexample.Query ||
		!strings.Contains(r.Display(), "[cancel-rule]") || !strings.Contains(r.Display(), "[cancel-example]") {
		t.Fatal(rec.queries, r, err)
	}
	g, _ = ForQuiz("java-happens-before", "1")
	rec = &searchCounter{}
	r, err = (Engine{Index: i, Scorer: rec}).Run(t.Context(), "go", sampleAt, g, Agentic)
	if err != nil || !r.Retried || len(rec.queries) != 2 || len(r.Sources) != 0 || !strings.Contains(r.Display(), "证据") {
		t.Fatal(rec.queries, r, err)
	}
	if _, ok := ForQuiz("go-cancel", "2"); ok {
		t.Fatal("reused review guide for unknown quiz version")
	}
}
