package knowledge

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"personal-agent/internal/observe"
	"personal-agent/internal/semantic"
)

const (
	passageWidth = 360
	passageStep  = 280
	shortNoteMax = 800
	mergedMax    = passageWidth + passageStep
	denseMin     = 0.49
	denseSupport = 0.40
	minEvidence  = 0.04
)

type source struct {
	body                     []rune
	summary                  string
	titleTerms, summaryTerms lexicalTerms
}

type passage struct {
	hit        Hit
	source     *source
	start, end int
	terms      lexicalTerms
	weights    map[string]float64
}

// Passage returns the original single passage selected by Hybrid.
func (h Hit) Passage() string {
	if h.bestSnippet != "" {
		return h.bestSnippet
	}
	return h.Snippet
}

func passages(notes []Note, project string) ([]passage, []semantic.Doc) {
	var chunks []passage
	var docs []semantic.Doc
	for _, n := range notes {
		if project != "" && n.Project != project {
			continue
		}
		src := &source{body: []rune(strings.Join(strings.Fields(n.Text), " ")), summary: n.Summary}
		for start := 0; start < len(src.body); start += passageStep {
			end := min(start+passageWidth, len(src.body))
			body := string(src.body[start:end])
			h := Hit{ID: n.ID, Title: n.Title, Date: n.Date, Project: n.Project, Snippet: body, bestSnippet: body}
			chunks = append(chunks, passage{hit: h, source: src, start: start, end: end})
			docs = append(docs, semantic.Doc{Text: n.Title + " " + body})
			if end == len(src.body) {
				break
			}
		}
	}
	return chunks, docs
}

func (i Index) Documents() ([]semantic.Doc, error) {
	notes, err := i.Load()
	if err != nil {
		return nil, err
	}
	_, docs := passages(notes, "")
	return docs, nil
}

func (i Index) Warm(ctx context.Context, s semantic.Scorer) (int, error) {
	docs, err := i.Documents()
	if err != nil {
		return 0, err
	}
	_, err = s.Scores(ctx, "", docs)
	return len(docs), err
}

func (i Index) Retrieve(question, keywords, project string) ([]Hit, error) {
	return i.Hybrid(context.Background(), nil, question, keywords, project)
}

type rankedPassage struct {
	index        int
	score        float64
	rewriteOnly  bool
	corroborated bool
}

// A partial or malformed result cannot be mixed with valid lexical scores.
func validScores(values []float64, count int) bool {
	if len(values) != count {
		return false
	}
	for _, v := range values {
		if math.IsNaN(v) || math.Abs(v) > 1.00001 {
			return false
		}
	}
	return true
}

func (i Index) Hybrid(ctx context.Context, s semantic.Scorer, question, keywords, project string) ([]Hit, error) {
	before := time.Now()
	notes, err := i.Load()
	if err != nil {
		observe.Step(ctx, "knowledge", before, err, 0)
		return nil, err
	}
	hits, e := rank(ctx, s, question, keywords, notes, project, 3)
	observe.Step(ctx, "knowledge", before, e, len(hits))
	return hits, e
}

func rank(ctx context.Context, s semantic.Scorer, question, keywords string, notes []Note, project string, limit int) ([]Hit, error) {
	if strings.TrimSpace(question) == "" || len([]rune(question)) > 1000 || len([]rune(keywords)) > 128 {
		return nil, fmt.Errorf("请输入 1–1000 字的问题")
	}
	chunks, docs := passages(notes, project)
	if len(chunks) == 0 {
		return nil, nil
	}

	var dense []float64
	if s != nil {
		before := time.Now()
		values, err := s.Scores(ctx, question, docs)
		if err == nil && !validScores(values, len(docs)) {
			err = fmt.Errorf("invalid score count")
		}
		observe.Step(ctx, "vector", before, err, len(values))
		if err == nil {
			dense = values
		}
	}

	idf := lexicalIndex(chunks)
	original, rewrite := parseLexical(question), parseLexical(keywords)
	normalizeWeights(original.words, idf)
	normalizeWeights(rewrite.words, idf)
	var ranked []rankedPassage
	for j, p := range chunks {
		q, k := matchLexical(original, p), matchLexical(rewrite, p)
		// A weak vector can suppress incidental overlap, never a specific
		// identifier or a high-coverage phrase in the user's question.
		supported := dense != nil && dense[j] >= denseSupport && q.score >= minEvidence
		if dense == nil && !q.strong && q.matches == 1 && len(original.words) > 4 {
			q.score = 0
		}
		if dense != nil {
			if !q.strong && dense[j] < denseSupport {
				q.score = 0
			}
			if dense[j] >= denseMin {
				q.score += 1.4 * (dense[j] - 0.45)
			}
		}
		// A rewrite can corroborate the user's question or recover a miss.
		// A rewrite alone does not displace evidence for the actual question.
		rewriteOnly := q.score < minEvidence
		score := q.score + min(0.06, 0.3*k.score)
		if rewriteOnly {
			if dense != nil && dense[j] < denseSupport {
				continue
			}
			score = k.score
		}
		if score >= minEvidence {
			ranked = append(ranked, rankedPassage{
				index: j, score: math.Round(score*1e9) / 1e9,
				rewriteOnly: rewriteOnly, corroborated: supported,
			})
		}
	}
	sort.SliceStable(ranked, func(a, b int) bool {
		x, y := ranked[a], ranked[b]
		if x.rewriteOnly != y.rewriteOnly {
			return !x.rewriteOnly
		}
		return x.score > y.score
	})
	var hits []Hit
	seen := map[string]bool{}
	for _, r := range ranked {
		if len(hits) == limit || r.rewriteOnly != ranked[0].rewriteOnly {
			break
		}
		h := chunks[r.index].hit
		// Keep a second supporting source even when the first hit is much
		// stronger. Require independent lexical and semantic support for it.
		sameProject := h.Project == chunks[ranked[0].index].hit.Project
		if r.score < 0.40*ranked[0].score && !(sameProject && r.corroborated) {
			continue
		}
		if seen[h.ID] {
			continue
		}
		seen[h.ID] = true
		h.Snippet = evidenceSnippet(chunks, r.index, original, rewrite)
		hits = append(hits, h)
	}
	return hits, nil
}

func evidenceSnippet(chunks []passage, index int, original, rewrite lexicalTerms) string {
	p := chunks[index]
	if len(p.source.body) <= shortNoteMax {
		return string(p.source.body)
	}
	best, gain := p, 0
	for _, j := range []int{index - 1, index + 1} {
		if j < 0 || j >= len(chunks) || chunks[j].source != p.source {
			continue
		}
		neighbor := chunks[j]
		left, right := complementaryTerms(p.terms, neighbor.terms, original, rewrite)
		if left > 0 && right > gain {
			best, gain = neighbor, right
		}
	}
	start, end := min(p.start, best.start), max(p.end, best.end)
	return string(p.source.body[start:min(end, start+mergedMax)])
}
