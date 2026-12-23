package knowledge

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"personal-agent/internal/semantic"
)

// Labels pair a source ID with the evidence expected in its snippet.
type recallCase struct {
	Question string   `json:"question"`
	Keywords string   `json:"keywords"`
	Project  string   `json:"project"`
	Labels   []string `json:"labels"`
}

// Use the same normalized model vectors as pgvector without opening a database.
// Fail the evaluation on an unavailable model instead of reporting sparse as hybrid.
type localEval struct {
	t     *testing.T
	cache map[string][]float32
}

func (s localEval) Scores(ctx context.Context, question string, docs []semantic.Doc) ([]float64, error) {
	texts := []string{question}
	for _, doc := range docs {
		if s.cache[doc.Text] == nil {
			texts = append(texts, doc.Text)
		}
	}
	for len(texts) > 0 {
		n := min(semantic.Batch, len(texts))
		v, err := (semantic.Client{}).Embed(ctx, texts[:n])
		if err != nil {
			s.t.Fatal(err)
		}
		for j, text := range texts[:n] {
			s.cache[text] = v[j]
		}
		texts = texts[n:]
	}
	out := make([]float64, len(docs))
	for i, doc := range docs {
		var dot, a, b float64
		for k, x := range s.cache[question] {
			u, v := float64(x), float64(s.cache[doc.Text][k])
			dot += u * v
			a += u * u
			b += v * v
		}
		out[i] = dot / math.Sqrt(a*b)
	}
	return out, nil
}

func TestCuratedRecall(t *testing.T) {
	mode := os.Getenv("PA_RECALL_TEST")
	if mode == "" {
		t.Skip("set PA_RECALL_TEST=sparse or hybrid for a curated snapshot")
	}
	var scorer semantic.Scorer
	switch mode {
	case "sparse":
	case "hybrid":
		scorer = localEval{t, map[string][]float32{}}
	default:
		t.Fatal("unknown evaluation mode")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	casesPath := os.Getenv("PA_RECALL_CASES")
	if casesPath == "" {
		casesPath = filepath.Join(home, ".config/personal-agent/recall-cases.json")
	}
	data, err := os.ReadFile(casesPath)
	if err != nil {
		t.Fatal(err)
	}
	var curated []recallCase
	if err := json.Unmarshal(data, &curated); err != nil {
		t.Fatal(err)
	}
	if len(curated) == 0 {
		t.Fatal("recall cases are empty")
	}
	idx := Index{File: filepath.Join(home, "wiki/.knowledge/index.jsonl")}
	notes, err := idx.Load()
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Note{}
	for _, n := range notes {
		byID[n.ID] = n
	}
	var positive, negative, first, anyHit, wrong, labels, found, evidence int
	var reciprocal float64
	var characters, sources int
	for j, c := range curated {
		hits, e := idx.Hybrid(t.Context(), scorer, c.Question, c.Keywords, c.Project)
		if e != nil {
			t.Fatal(e)
		}
		if len(hits) > 3 {
			t.Fatal("too many sources")
		}
		rank := map[string]int{}
		var ids []string
		for i, h := range hits {
			if rank[h.ID] != 0 || byID[h.ID].ID == "" || c.Project != "" && byID[h.ID].Project != c.Project {
				t.Fatalf("case %d: invalid source", j+1)
			}
			rank[h.ID] = i + 1
			ids = append(ids, h.ID)
		}
		if len(c.Labels) == 0 {
			negative++
			if len(hits) > 0 {
				wrong++
				t.Logf("case %02d false positive %v", j+1, ids)
			}
			continue
		}
		positive++
		sources += len(hits)
		for _, h := range hits {
			characters += len([]rune(h.Snippet))
		}
		best := 4
		for _, label := range c.Labels {
			parts := strings.Split(label, ":")
			id := parts[0]
			n := byID[id]
			if n.ID == "" || c.Project != "" && c.Project != n.Project {
				t.Fatalf("outdated label %s", id)
			}
			labels++
			r := rank[id]
			ok := r > 0
			for _, word := range parts[1:] {
				if !strings.Contains(n.Text, word) {
					t.Fatalf("outdated evidence in %s: %s", id, word)
				}
				ok = ok && strings.Contains(hits[r-1].Snippet, word)
			}
			if r > 0 {
				found++
				best = min(best, r)
			}
			if ok {
				evidence++
			} else {
				t.Logf("case %02d missing evidence %s rank=%d got=%v", j+1, id, r, ids)
			}
		}
		if best == 1 {
			first++
		} else {
			t.Logf("case %02d first relevant rank=%d (4=miss) got=%v", j+1, best, ids)
		}
		if best <= 3 {
			anyHit++
			reciprocal += 1 / float64(best)
		}
	}
	t.Logf("%s notes=%d top1=%d/%d hit@3=%d/%d MRR@3=%.3f recall@3=%d/%d evidence@3=%d/%d falsePositive=%d/%d", mode, len(notes), first, positive, anyHit, positive, reciprocal/float64(positive), found, labels, evidence, labels, wrong, negative)
	t.Logf("per positive: sources=%.2f snippet runes=%.0f", float64(sources)/float64(positive), float64(characters)/float64(positive))
	// Floors from the v0.9 snapshot. These checks are opt-in because the vault evolves.
	if mode == "hybrid" && (first < 32 || anyHit < 34 || found < 37 || evidence < 34 || wrong > 1) ||
		mode == "sparse" && (first < 30 || anyHit < 33 || found < 36 || evidence < 33 || wrong > 3) {
		t.Error("recall regression against v0.9, inspect the cases and snapshot above")
	}
}
