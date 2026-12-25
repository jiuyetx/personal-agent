// Package evaluation exercises application contracts using synthetic data.
package evaluation

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/cli"
	"personal-agent/internal/knowledge"
	"personal-agent/internal/planner"
	"personal-agent/internal/semantic"
)

const alpha = "alpha"
const archive = "归档校验的开始标记为 LARCH-41。"

func fixture(t *testing.T) knowledge.Index {
	t.Helper()
	path := filepath.Join(t.TempDir(), "notes.ndjson")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	enc := json.NewEncoder(file)
	for _, note := range []knowledge.Note{
		{ID: "archive-a", Project: alpha, Title: "Zip64 归档校验 合并回执", Text: archive + strings.Repeat("此段用于描述过程。", 52) + "合并回执标记为 MAPLE-83。"},
		{ID: "archive-b", Project: "beta", Title: "Zip64 归档校验 合并回执", Text: "合并回执标记为 BIRCH-92。"},
		{ID: "tea", Project: alpha, Title: "茶会", Text: "地点在松林厅，颜色是蓝色，活动编号 T-208。"},
		{ID: "cache", Project: alpha, Title: "缓存过期 TTL", Text: "固定有效期 180 秒，不续期。"},
		{ID: "queue", Project: alpha, Title: "队列重试 DEAD-LETTER", Text: "最多重试 4 次，随后进入死信队列。"},
		{ID: "catalog", Project: "beta", Title: "商品目录 SKU-420", Text: "库存只来自每日快照。"},
		{ID: "unicode", Project: alpha, Title: "Unicode 字素", Text: "测试采用 emoji 🦉 与组合字符。"},
	} {
		note.Path = "fixture/" + note.ID + ".md"
		if err := enc.Encode(note); err != nil {
			t.Fatal(err)
		}
	}
	return knowledge.Index{File: path}
}

type scorer func(context.Context, string, []semantic.Doc) ([]float64, error)

func (s scorer) Scores(ctx context.Context, q string, d []semantic.Doc) ([]float64, error) {
	return s(ctx, q, d)
}

func TestEvalRetrieval(t *testing.T) {
	index := fixture(t)
	type item struct {
		name, q, rewrite, project, first, evidence string
		invalid                                    bool
		dense                                      semantic.Scorer
	}
	unavailable := scorer(func(context.Context, string, []semantic.Doc) ([]float64, error) {
		return nil, errors.New("synthetic embedding failure")
	})
	scores := func(v float64) scorer {
		return func(_ context.Context, _ string, docs []semantic.Doc) ([]float64, error) {
			out := make([]float64, len(docs))
			for i := range out {
				out[i] = v
			}
			return out, nil
		}
	}
	for _, tc := range []item{
		{name: "split_evidence", q: "Zip64 归档校验 合并回执", project: alpha, first: "archive-a", evidence: "LARCH-41|MAPLE-83"},
		{name: "scope_collision_beta", q: "Zip64 合并回执", project: "beta", first: "archive-b", evidence: "BIRCH-92"},
		{name: "scope_collision_alpha", q: "Zip64 合并回执", project: alpha, first: "archive-a", evidence: "MAPLE-83"},
		{name: "wrong_scope_tea", q: "茶会", project: "beta"},
		{name: "wrong_scope_catalog", q: "SKU-420", project: alpha},
		{name: "missing_project", q: "茶会", project: "none"},
		{name: "unscoped_catalog", q: "SKU-420", first: "catalog", evidence: "每日快照"},
		{name: "chinese_title", q: "茶会", first: "tea", evidence: "松林厅|蓝色"},
		{name: "ascii_lowercase", q: "ttl", first: "cache", evidence: "180"},
		{name: "punctuated_identifier", q: "DEAD-LETTER", first: "queue", evidence: "死信"},
		{name: "mixed_punctuation", q: "Unicode，字素？", first: "unicode", evidence: "🦉"},
		{name: "ascii_case_fold", q: "sKu-420", first: "catalog", evidence: "库存"},
		{name: "unrelated_space", q: "火星公转周期"},
		{name: "unrelated_cooking", q: "提拉米苏用什么奶酪"},
		{name: "unrelated_code", q: "HTTP/3 QPACK"},
		{name: "punctuation_only", q: "？！"},
		{name: "rewrite_distraction", q: "TTL", rewrite: "茶会", first: "cache", evidence: "180"},
		{name: "rewrite_recovery", q: "哪项活动要参加", rewrite: "茶会", first: "tea", evidence: "松林厅"},
		{name: "rewrite_scope", q: "哪项活动要参加", rewrite: "茶会", project: "beta"},
		{name: "embedding_error", q: "茶会", first: "tea", evidence: "松林厅", dense: unavailable},
		{name: "embedding_nan", q: "茶会", first: "tea", dense: scores(math.NaN())},
		{name: "embedding_invalid_range", q: "茶会", first: "tea", dense: scores(2)},
		{name: "embedding_wrong_count", q: "茶会", first: "tea", dense: scorer(func(context.Context, string, []semantic.Doc) ([]float64, error) { return []float64{0.9}, nil })},
		{name: "weak_embedding_keeps_exact_id", q: "SKU-420", first: "catalog", dense: scores(0.05)},
		{name: "blank_question", q: " \t ", invalid: true},
		{name: "question_limit", q: strings.Repeat("山", 1001), invalid: true},
		{name: "rewrite_limit", q: "茶会", rewrite: strings.Repeat("山", 129), invalid: true},
		{name: "question_at_limit", q: strings.Repeat("山", 1000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hits, err := index.Hybrid(t.Context(), tc.dense, tc.q, tc.rewrite, tc.project)
			if tc.invalid {
				if err == nil || len(hits) != 0 {
					t.Fatal("expected rejection")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.first == "" {
				if len(hits) != 0 {
					t.Fatalf("expected abstention, got %s", hits[0].ID)
				}
				return
			}
			if len(hits) == 0 || hits[0].ID != tc.first || len(hits) > 3 {
				t.Fatalf("expected first hit %s, got %v", tc.first, hits)
			}
			seen := map[string]bool{}
			for _, hit := range hits {
				if seen[hit.ID] || (tc.project != "" && tc.project != hit.Project) {
					t.Fatal("duplicate or out-of-scope evidence")
				}
				seen[hit.ID] = true
			}
			for _, token := range strings.Split(tc.evidence, "|") {
				if !strings.Contains(hits[0].Snippet, token) {
					t.Fatalf("missing evidence %q", token)
				}
			}
		})
	}
}

type model func(chat.Request) (string, error)

func (m model) Complete(_ context.Context, r chat.Request) (string, error) { return m(r) }

func TestEvalAnswer(t *testing.T) {
	index := fixture(t)
	for _, tc := range []struct {
		name, q, project, answer string
		calls                    int
		outcome                  string
	}{
		{"valid_citation", "茶会", alpha, "松林厅 [tea]", 1, "accept"},
		{"repeat_citation", "茶会", alpha, "松林厅 [tea]，蓝色 [tea]", 1, "accept"},
		{"no_citation", "茶会", alpha, "松林厅", 1, "reject"},
		{"unknown_citation", "茶会", alpha, "松林厅 [made-up]", 1, "reject"},
		{"mixed_citations", "茶会", alpha, "松林厅 [tea] [made-up]", 1, "reject"},
		{"out_of_scope_citation", "Zip64", "beta", "标记为 LARCH-41 [archive-a]", 1, "reject"},
		{"fullwidth_brackets", "茶会", alpha, "松林厅 ［tea］", 1, "reject"},
		{"citation_case_mismatch", "茶会", alpha, "松林厅 [TEA]", 1, "reject"},
		{"malformed_citation", "茶会", alpha, "松林厅 [tea", 1, "reject"},
		{"blank_model_output", "茶会", alpha, "   ", 1, "error"},
		{"model_error", "茶会", alpha, "", 1, "error"},
		{"missing_evidence", "天王星轨道", "", "", 0, "abstain"},
		{"cross_project_abstention", "茶会", "beta", "", 0, "abstain"},
		{"unknown_project_abstention", "茶会", "unknown", "", 0, "abstain"},
		{"empty_question", "", alpha, "", 0, "error"},
		{"question_too_long", strings.Repeat("山", 1001), alpha, "", 0, "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			var out strings.Builder
			app := cli.App{Project: tc.project, Index: index, Out: &out, Session: chat.Session{Model: model(func(r chat.Request) (string, error) {
				calls++
				if len(r.History) > 0 || len(r.Memories) > 0 || len(r.Sources) == 0 {
					t.Fatal("unexpected model context")
				}
				if tc.name == "model_error" {
					return "", errors.New("synthetic model failure")
				}
				return tc.answer, nil
			})}}
			err := app.Execute(t.Context(), "/agent "+tc.q)
			if calls != tc.calls || (err != nil) != (tc.outcome == "error") {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
			line, _, _ := strings.Cut(out.String(), "\n")
			switch tc.outcome {
			case "accept":
				if line != tc.answer {
					t.Fatal("valid answer suppressed")
				}
			case "reject":
				if !strings.Contains(line, "引用无法核对") {
					t.Fatal("invalid citation passed")
				}
			case "abstain":
				if !strings.Contains(line, "没有找到相关内容") {
					t.Fatal("missing abstention")
				}
			}
			state, err := app.Session.Load(t.Context())
			if err != nil || len(state.History) != 0 {
				t.Fatal("RAG wrote into chat history")
			}
		})
	}
}

func TestEvalPlanner(t *testing.T) {
	index := fixture(t)
	const choice = `{"tool":"search_notes","query":"茶会"}`
	const outline = `{"title":"茶会准备","steps":[{"task":"确认松林厅","minutes":15}]}`
	for _, tc := range []struct {
		name, pick, compose string
		wantCalls           int
		valid               bool
	}{
		{"valid_preview", choice, outline, 3, true},
		{"unknown_tool", `{"tool":"lookup","query":"茶会"}`, outline, 1, false},
		{"archive_tool", `{"tool":"archive","query":"茶会"}`, outline, 1, false},
		{"empty_tool", `{"tool":"","query":"茶会"}`, outline, 1, false},
		{"missing_query", `{"tool":"search_notes"}`, outline, 1, false},
		{"blank_query", `{"tool":"search_notes","query":"   "}`, outline, 1, false},
		{"long_query", `{"tool":"search_notes","query":"` + strings.Repeat("山", 129) + `"}`, outline, 1, false},
		{"query_type", `{"tool":"search_notes","query":42}`, outline, 1, false},
		{"unexpected_path", `{"tool":"search_notes","query":"茶会","path":"fixture"}`, outline, 1, false},
		{"trailing_tool_object", choice + `{}`, outline, 1, false},
		{"malformed_tool", `{"tool":"search_notes"`, outline, 1, false},
		{"outline_archive", choice, `{"title":"茶会","steps":[{"task":"检查杯子","minutes":15}],"archive":true}`, 3, false},
		{"outline_missing_title", choice, `{"steps":[{"task":"检查杯子","minutes":15}]}`, 3, false},
		{"outline_no_steps", choice, `{"title":"茶会","steps":[]}`, 3, false},
		{"outline_negative_minutes", choice, `{"title":"茶会","steps":[{"task":"检查杯子","minutes":-1}]}`, 3, false},
		{"outline_overlong_step", choice, `{"title":"茶会","steps":[{"task":"` + strings.Repeat("山", 141) + `","minutes":15}]}`, 3, false},
		{"outline_overlong_duration", choice, `{"title":"茶会","steps":[{"task":"检查杯子","minutes":241}]}`, 3, false},
		{"outline_minutes_at_limit", choice, `{"title":"茶会","steps":[{"task":"检查杯子","minutes":240}]}`, 3, true},
		{"outline_trailing_object", choice, outline + `{}`, 3, false},
		{"outline_control_character", choice, `{"title":"茶会","steps":[{"task":"检查杯子\n另起一行","minutes":15}]}`, 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			e := planner.Engine{Owner: "fixture", Index: index, Model: model(func(r chat.Request) (string, error) {
				calls++
				if r.Stage == "compose" {
					return tc.compose, nil
				}
				if calls == 2 {
					if len(r.Sources) != 1 || r.Sources[0].ID != "tea" {
						t.Fatal("missing tool observation")
					}
					return `{"tool":"search_memory","query":"茶会"}`, nil
				}
				return tc.pick, nil
			})}
			at := time.Date(2026, 12, 31, 14, 0, 0, 0, planner.China)
			run, err := e.Build(t.Context(), alpha, "明天安排茶会", at)
			if (err == nil) != tc.valid || calls != tc.wantCalls {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
			if run.Archive != "" || run.ReminderID != 0 {
				t.Fatal("unconfirmed side effect")
			}
			if tc.valid && (run.Status != planner.Draft || run.Date != "2027-01-01" || len(run.Trace) != 3) {
				t.Fatal("invalid preview state")
			}
			if !tc.valid && run.Status != planner.Failed {
				t.Fatal("invalid rejection state")
			}
		})
	}
}
