package knowledge

import (
	"context"
	"fmt"
	"math"
	"personal-agent/internal/semantic"
	"sort"
	"strings"
	"unicode"
)

// Sparse vectors need no embedding server. A Han bigram survives longer questions
// such as “下次茶会在哪里”, while ASCII identifiers are kept whole.
func vector(text string) map[string]float64 {
	v := map[string]float64{}
	for _, word := range terms(text) {
		r := []rune(word)
		if unicode.Is(unicode.Han, r[0]) {
			for j := 1; j < len(r); j++ {
				k := string(r[j-1 : j+1])
				switch k {
				case "什么", "哪些", "怎么", "如何", "哪里", "在哪", "需要", "我的", "请问", "帮我", "可以", "我们", "是否", "这个", "那个", "关于", "时候", "一下", "应该", "笔记", "记录":
					continue
				}
				v[k]++
			}
		} else {
			v[word]++
		}
	}
	return v
}
func weight(v, df map[string]float64, n int) float64 {
	var norm float64
	for k, f := range v {
		w := (1 + math.Log(f)) * (1 + math.Log(float64(n+1)/(df[k]+1)))
		v[k] = w
		norm += w * w
	}
	return math.Sqrt(norm)
}

// Retrieve ranks overlapping passages within the authorized project, retaining
// only the best passage per source. Rebuild on read for the small curated vault.
func (i Index) Retrieve(question, keywords, project string) ([]Hit, error) {
	return i.Hybrid(context.Background(), nil, question, keywords, project)
}
func passages(notes []Note, project string) ([]Hit, []semantic.Doc) {
	var hits []Hit
	var docs []semantic.Doc
	for _, n := range notes {
		if project != "" && n.Project != project {
			continue
		}
		body := []rune(strings.Join(strings.Fields(n.Text), " "))
		for start := 0; start < len(body); start += 280 {
			end := min(start+360, len(body))
			text := string(body[start:end])
			hits = append(hits, Hit{ID: n.ID, Title: n.Title, Date: n.Date, Project: n.Project, Snippet: text})
			docs = append(docs, semantic.Doc{Text: n.Title + " " + text})
			if end == len(body) {
				break
			}
		}
	}
	return hits, docs
}
func (i Index) Documents() ([]semantic.Doc, error) {
	notes, e := i.Load()
	if e != nil {
		return nil, e
	}
	_, docs := passages(notes, "")
	return docs, nil
}
func (i Index) Warm(ctx context.Context, s semantic.Scorer) (int, error) {
	docs, e := i.Documents()
	if e != nil {
		return 0, e
	}
	_, e = s.Scores(ctx, "", docs)
	return len(docs), e
}
func (i Index) Hybrid(ctx context.Context, s semantic.Scorer, question, keywords, project string) ([]Hit, error) {
	if strings.TrimSpace(question) == "" || len([]rune(question)) > 1000 || len([]rune(keywords)) > 128 {
		return nil, fmt.Errorf("请输入 1–1000 字的问题")
	}
	notes, e := i.Load()
	if e != nil {
		return nil, e
	}
	type passage struct {
		hit   Hit
		v     map[string]float64
		score float64
	}
	var all []passage
	df := map[string]float64{}
	chunks, docs := passages(notes, project)
	for j, h := range chunks {
		v := vector(docs[j].Text)
		for k := range v {
			df[k]++
		}
		all = append(all, passage{hit: h, v: v})
	}
	var dense []float64
	if s != nil {
		if values, err := s.Scores(ctx, question, docs); err == nil && len(values) == len(docs) {
			dense = values
		}
	}
	q := vector(question + " " + keywords + " " + keywords)
	for k := range q {
		if df[k] == 0 {
			delete(q, k)
		}
	}
	qnorm := weight(q, df, len(all))
	if qnorm == 0 && dense == nil {
		return nil, nil
	}
	for i := range all {
		p := &all[i]
		norm := weight(p.v, df, len(all))
		if norm > 0 && qnorm > 0 {
			for k, w := range q {
				p.score += w * p.v[k]
			}
			p.score /= qnorm * norm
		}
		// One generic shared word can dominate TF-IDF for an unrelated question.
		// Preserve exact lookups even if the embedding is weak.
		if dense != nil && dense[i] < 0.32 && !strings.Contains(normalize(docs[i].Text), normalize(question)) {
			p.score = 0
			continue
		}
		if dense != nil && dense[i] >= 0.49 {
			p.score += 1.4 * (dense[i] - 0.45)
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].score > all[j].score })
	var hits []Hit
	seen := map[string]bool{}
	for _, p := range all {
		if p.score < 0.04 || p.score < all[0].score*0.35 || len(hits) == 3 {
			break
		}
		if !seen[p.hit.ID] {
			hits = append(hits, p.hit)
			seen[p.hit.ID] = true
		}
	}
	return hits, nil
}
