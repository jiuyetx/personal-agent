package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"personal-agent/internal/semantic"
)

type rankingScorer func(context.Context, string, []semantic.Doc) ([]float64, error)

func (f rankingScorer) Scores(ctx context.Context, q string, docs []semantic.Doc) ([]float64, error) {
	return f(ctx, q, docs)
}

func rankingIndex(t *testing.T, notes ...Note) Index {
	t.Helper()
	path := filepath.Join(t.TempDir(), "notes.jsonl")
	var rows strings.Builder
	enc := json.NewEncoder(&rows)
	for _, n := range notes {
		n.Path = n.ID + ".md"
		if err := enc.Encode(n); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, []byte(rows.String()), 0600); err != nil {
		t.Fatal(err)
	}
	return Index{File: path}
}

func requireTopHit(t *testing.T, hits []Hit, err error, id string) Hit {
	t.Helper()
	if err != nil || len(hits) == 0 || hits[0].ID != id {
		t.Fatalf("want %q first, got %+v, error %v", id, hits, err)
	}
	return hits[0]
}

func TestHybridKeepsQuestionAndRewriteSeparate(t *testing.T) {
	idx := rankingIndex(t,
		Note{ID: "rewrite", Title: "季度库存盘点", Text: "季度库存盘点关注货位编码、现存数量和账实差异。"},
		Note{ID: "original", Title: "活动预算审批", Text: "活动预算审批由财务和活动负责人会签。"},
	)
	hits, err := idx.Retrieve("活动预算审批", "季度库存盘点 季度库存盘点 季度库存盘点", "")
	requireTopHit(t, hits, err, "original")
	if len(hits) != 1 {
		t.Fatal("unrelated rewrite should not add a second source")
	}

	hits, err = idx.Retrieve("如何分辨清单有没有错？", "季度库存盘点", "")
	requireTopHit(t, hits, err, "rewrite")

	hits, err = idx.Hybrid(t.Context(), weakSimilarity{}, "彗星的直径是多少？", "季度库存盘点", "")
	if err != nil || len(hits) != 0 {
		t.Fatal("negative semantic evidence should block a rewrite-only result", hits, err)
	}
}

func TestHybridLexicalSurvivesWeakDense(t *testing.T) {
	for _, tc := range []struct {
		name, q, title, summary, body string
	}{
		{
			name:  "whole identifier",
			q:     "为什么 ExecutorLatchV2 有时无法终止？",
			title: "停机检查", body: "先调用 ExecutorLatchV2，再等调度器释放资源。",
		},
		{
			name:  "coverage",
			q:     "打开检修窗口的步骤？",
			title: "操作手册", body: "先打开检修窗口，再停止定时任务。",
		},
		{
			name:  "title",
			q:     "供应商名单",
			title: "供应商名单", body: "记录每周五归档，文件由负责采购的同事保管。",
		},
		{
			name:  "summary",
			q:     "预算复核",
			title: "季度台账", summary: "预算复核", body: "完成后由财务组签字归档，原始流水保留三个月。",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			idx := rankingIndex(t,
				Note{ID: "near", Title: "例行检查", Text: "调用 ExecutorLatchV20 后等待一秒。"},
				Note{ID: "right", Title: tc.title, Summary: tc.summary, Text: tc.body},
			)
			scorer := rankingScorer(func(context.Context, string, []semantic.Doc) ([]float64, error) {
				return []float64{0.15, 0.08}, nil
			})
			hits, err := idx.Hybrid(t.Context(), scorer, tc.q, "", "")
			h := requireTopHit(t, hits, err, "right")
			if len(hits) != 1 || h.Snippet != tc.body {
				t.Fatalf("want the raw body of the matching note, got %+v", hits)
			}
		})
	}
}

func TestHybridRejectsIncidentalOverlap(t *testing.T) {
	idx := rankingIndex(t, Note{ID: "outfit", Title: "登山准备", Text: "请带橙色雨披和适合岩石路面的鞋。"})
	for _, scorer := range []semantic.Scorer{
		nil,
		rankingScorer(func(context.Context, string, []semantic.Doc) ([]float64, error) {
			return []float64{0.10}, nil
		}),
	} {
		hits, err := idx.Hybrid(t.Context(), scorer, "橙色彗星的平均直径是多少？", "", "")
		if err != nil || len(hits) != 0 {
			t.Fatalf("want no hit from an incidental color match, got %+v, error %v", hits, err)
		}
	}
}

func TestHybridFallsBackAndKeepsSemanticOnlyEvidence(t *testing.T) {
	idx := rankingIndex(t, Note{
		ID: "spill", Title: "值班交接", Text: "遇到液体渗出时，用吸附材料圈定范围。",
	})
	const semanticQuery = "地面漏水应该先怎样处理？"
	hits, err := idx.Retrieve(semanticQuery, "", "")
	if err != nil || len(hits) != 0 {
		t.Fatalf("fixture should need semantic evidence, got %+v, error %v", hits, err)
	}
	semanticOnly := rankingScorer(func(_ context.Context, q string, _ []semantic.Doc) ([]float64, error) {
		if q != semanticQuery {
			t.Errorf("want the question as the embedding input, got %q", q)
		}
		return []float64{0.78}, nil
	})
	hits, err = idx.Hybrid(t.Context(), semanticOnly, semanticQuery, "库存核对", "")
	requireTopHit(t, hits, err, "spill")

	for _, tc := range []struct {
		name   string
		values []float64
		err    error
	}{
		{name: "unavailable", values: []float64{0.93}, err: errors.New("offline")},
		{name: "short response", values: nil},
		{name: "non-finite", values: []float64{math.NaN()}},
		{name: "out of range", values: []float64{1.2}},
		{name: "long response", values: []float64{0.93, 0.99}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scorer := rankingScorer(func(context.Context, string, []semantic.Doc) ([]float64, error) {
				return tc.values, tc.err
			})
			hits, err := idx.Hybrid(t.Context(), scorer, "液体渗出", "", "")
			requireTopHit(t, hits, err, "spill")
			hits, err = idx.Hybrid(t.Context(), scorer, semanticQuery, "", "")
			if err != nil || len(hits) != 0 {
				t.Fatalf("invalid semantic response should fall back to sparse, got %+v, error %v", hits, err)
			}
		})
	}
}

func TestHybridEmbeddingInputsAndProjectIsolation(t *testing.T) {
	first, second := strings.Repeat("甲", 300), strings.Repeat("乙", 199)
	raw := first + "\n\t" + second
	idx := rankingIndex(t,
		Note{ID: "scoped", Project: "ops", Title: "清单", Summary: "摘要里的内部标签", Text: raw},
		Note{ID: "other", Project: "research", Title: "震源测定", Text: "震源测定使用不同的观测台。"},
	)
	body := []rune(first + " " + second)
	want := []semantic.Doc{{Text: "清单 " + string(body[:360])}, {Text: "清单 " + string(body[280:])}}
	scorer := rankingScorer(func(_ context.Context, q string, docs []semantic.Doc) ([]float64, error) {
		if q != "震源测定" || !reflect.DeepEqual(docs, want) {
			t.Fatalf("unexpected embedding request, question %q, docs %+v", q, docs)
		}
		return []float64{0.03, 0.03}, nil
	})
	hits, err := idx.Hybrid(t.Context(), scorer, "震源测定", "观测台", "ops")
	if err != nil || len(hits) != 0 {
		t.Fatalf("want the other project excluded, got %+v, error %v", hits, err)
	}
	docs, err := idx.Documents()
	if err != nil || !reflect.DeepEqual(docs, append(want, semantic.Doc{Text: "震源测定 震源测定使用不同的观测台。"})) {
		t.Fatalf("unexpected snapshot embeddings %+v, error %v", docs, err)
	}
}

func TestHybridReturnsAtMostThreeDistinctNotes(t *testing.T) {
	var notes []Note
	for _, id := range []string{"a", "b", "c", "d"} {
		notes = append(notes, Note{
			ID: id, Title: "应急交接协议", Text: strings.Repeat("详见应急交接协议。", 110),
		})
	}
	idx := rankingIndex(t, notes...)
	hits, err := idx.Retrieve("应急交接协议", "", "")
	if err != nil || len(hits) != 3 {
		t.Fatalf("want three results, got %d, error %v", len(hits), err)
	}
	seen := map[string]bool{}
	for _, hit := range hits {
		if seen[hit.ID] {
			t.Fatalf("duplicate note %q", hit.ID)
		}
		seen[hit.ID] = true
	}
}

func TestHybridBuildsEvidenceFromOriginalNote(t *testing.T) {
	t.Run("short note", func(t *testing.T) {
		body := "停机之后读取压力值。 " + strings.Repeat("甲", 785)
		idx := rankingIndex(t, Note{
			ID: "short", Title: "停机验收", Text: strings.Replace(body, " ", "\n\t", 1),
		})
		hits, err := idx.Retrieve("停机验收", "", "")
		h := requireTopHit(t, hits, err, "short")
		size := len([]rune(h.Passage()))
		if h.Snippet != body || size < 1 || size > 360 || !strings.Contains(body, h.Passage()) {
			t.Fatalf("want full note and original single passage, got %d / %d runes", len([]rune(h.Snippet)), len([]rune(h.Passage())))
		}
	})

	t.Run("title match does not favor a short tail", func(t *testing.T) {
		body := "先向现场主管登记。" + strings.Repeat("甲", 913)
		idx := rankingIndex(t, Note{ID: "title", Title: "停机验收", Text: body})
		hits, err := idx.Retrieve("停机验收", "", "")
		h := requireTopHit(t, hits, err, "title")
		if h.Snippet != h.Passage() || len([]rune(h.Snippet)) != 360 {
			t.Fatalf("want one full-sized passage, got %d runes", len([]rune(h.Snippet)))
		}
	})

	t.Run("complementary neighbor", func(t *testing.T) {
		body := strings.Repeat("甲", 180) + "先关闭油压阀。" +
			strings.Repeat("乙", 230) + "再重启电机。" + strings.Repeat("丙", 420)
		idx := rankingIndex(t, Note{ID: "long", Title: "检修步骤", Text: body})
		hits, err := idx.Retrieve("油压阀 重启电机", "", "")
		h := requireTopHit(t, hits, err, "long")
		if h.Snippet != string([]rune(body)[:640]) {
			t.Fatalf("want the exact union of the first two passages, got %d runes", len([]rune(h.Snippet)))
		}
		single := h.Passage()
		if len([]rune(single)) != 360 || !strings.Contains(body, single) ||
			strings.Contains(single, "油压阀") == strings.Contains(single, "重启电机") {
			t.Fatal("the retained passage should contain exactly one piece of evidence")
		}
	})

	t.Run("overlap alone", func(t *testing.T) {
		body := strings.Repeat("甲", 310) + "温控探头" + strings.Repeat("乙", 520)
		idx := rankingIndex(t, Note{ID: "same", Title: "巡检清单", Text: body})
		hits, err := idx.Retrieve("温控探头", "", "")
		h := requireTopHit(t, hits, err, "same")
		if h.Snippet != h.Passage() || len([]rune(h.Snippet)) != 360 {
			t.Fatalf("a duplicate hit in the overlap should retain a single passage of evidence")
		}
	})
}
