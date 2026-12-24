package reviewrag

import (
	"context"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/knowledge"
	"personal-agent/internal/semantic"
)

// The assessment corpus and manual labels are separate from production
// notes and from the guide's phrase groups. This suite is a reproducible
// benchmark, not the W12 blind set.
type evaluationCase struct {
	name, project, key, question string
	want                         map[string]string // expected source -> a manually verified evidence fragment
}

var assessment = []evaluationCase{
	{"取消与缓冲", "go", "go-cancel", "", map[string]string{"cancel-rule": "下游退出", "cancel-example": "容纳更多积压"}},
	{"阻塞的发送端", "go", "go-cancel", "请求方断开后 goroutine 发送 channel 怎么退出", map[string]string{"cancel-rule": "下游退出", "cancel-example": "容纳更多积压"}},
	{"请求截止时间", "go", "go-context", "", map[string]string{"ctx-rule": "继承父上下文", "ctx-example": "保留到超时"}},
	{"HTTP 子上下文", "go", "go-context", "Go HTTP 请求超时怎么处理 context 资源", map[string]string{"ctx-rule": "继承父上下文", "ctx-example": "保留到超时"}},
	{"计数器并发", "java", "java-happens-before", "", map[string]string{"java-rule": "count++ 是读改写序列", "java-example": "读到同一个旧值"}},
	{"并发覆盖", "java", "java-happens-before", "为什么 Java volatile count++ 还是会错", map[string]string{"java-rule": "count++ 是读改写序列", "java-example": "读到同一个旧值"}},
	{"发件箱事务", "data", "postgres-outbox", "", map[string]string{"outbox-rule": "提交后分开投递", "outbox-example": "不存在的订单"}},
	{"提交和发送", "data", "postgres-outbox", "PostgreSQL 业务记录与 Outbox 能否同时提交", map[string]string{"outbox-rule": "提交后分开投递", "outbox-example": "不存在的订单"}},
	{"重投处理", "data", "postgres-idempotency", "", map[string]string{"dedup-rule": "消息编号做幂等键", "dedup-example": "误认为已执行"}},
	{"幂等键", "data", "postgres-idempotency", "PostgreSQL 消息重复投递怎样用数据库幂等", map[string]string{"dedup-rule": "消息编号做幂等键", "dedup-example": "误认为已执行"}},
	{"命中却答错", "agent", "rag-evidence", "", map[string]string{"rag-rule": "回答所需的证据", "rag-example": "击中标题和开头"}},
	{"片段考核", "agent", "rag-evidence", "RAG Top3 看到了相关笔记却答错", map[string]string{"rag-rule": "回答所需的证据", "rag-example": "击中标题和开头"}},
	{"空项目无全局权限", "", "go-cancel", "", nil},
	{"同题在其他项目", "java", "go-context", "Go HTTP context 超时 WithTimeout", nil},
	{"相似笔记已撤权", "closed", "java-happens-before", "", nil},
	{"相似笔记尚未生效", "future", "postgres-outbox", "", nil},
	{"相似笔记已过期", "expired", "rag-evidence", "", nil},
	{"只有邻近主题的笔记", "go", "java-happens-before", "Go channel goroutine 计数器 volatile", nil},
}

var sampleAt = time.Date(2030, 4, 17, 10, 0, 0, 0, time.UTC)

func TestAssessment(t *testing.T) {
	idx := knowledge.Index{File: "../../testdata/w7-review.ndjson"}
	var scorer semantic.Scorer
	if os.Getenv("PA_W7_EMBED") == "1" {
		scorer = &localScorer{docs: map[string][]float32{}}
	}
	if s, ok := scorer.(*localScorer); ok {
		docs, err := idx.Documents()
		if err != nil {
			t.Fatal(err)
		}
		// Production also warms documents. Queries are embedded per request.
		for len(docs) > 0 {
			n := min(semantic.Batch, len(docs))
			if _, err = s.Scores(t.Context(), "", docs[:n]); err != nil {
				t.Fatal(err)
			}
			docs = docs[n:]
		}
	}
	for _, variant := range []struct {
		name string
		mode Mode
	}{{"baseline", Baseline}, {"reranked", Reranked}, {"agentic", Agentic}} {
		t.Run(variant.name, func(t *testing.T) {
			e := Engine{Index: idx, Scorer: scorer}
			var durations []time.Duration
			expected, matched, evidence, hits, irrelevant, negatives, falsePositives, retries := 0, 0, 0, 0, 0, 0, 0, 0
			const rounds = 5
			for run := 0; run < rounds; run++ {
				for _, tc := range assessment {
					g, ok := ForQuiz(tc.key, "1")
					if !ok {
						t.Fatal(tc.key)
					}
					if tc.question != "" {
						g.Query = tc.question
					}
					start := time.Now()
					result, err := e.Run(t.Context(), tc.project, sampleAt, g, variant.mode)
					durations = append(durations, time.Since(start))
					if err != nil {
						t.Fatal(tc.name, err)
					}
					if run != 0 {
						continue
					}
					if result.Retried {
						retries++
					}
					if len(tc.want) == 0 {
						negatives++
						if len(result.Sources) > 0 {
							falsePositives++
						}
					}
					expected += len(tc.want)
					hits += len(result.Sources)
					var ids []string
					for _, s := range result.Sources {
						if s.Hit.Project != tc.project || !idx.Current(tc.project, result.Revisions, sampleAt) {
							t.Fatal("unauthorized evidence", tc.name, s.Hit.ID)
						}
						ids = append(ids, s.Hit.ID)
						needle, yes := tc.want[s.Hit.ID]
						if !yes {
							irrelevant++
							continue
						}
						matched++
						excerpts := s.Principle + "\n" + s.Counterexample
						if variant.mode == Baseline {
							excerpts = s.Hit.Snippet
						}
						if strings.Contains(excerpts, needle) {
							evidence++
						}
					}
					t.Log(tc.name, ids, "retry", result.Retried)
				}
			}
			slices.Sort(durations)
			p95 := durations[int(math.Ceil(.95*float64(len(durations))))-1]
			t.Logf("vector=%t Recall@3=%d/%d evidence=%d/%d negative false hits=%d/%d irrelevant refs=%d/%d retries=%d/%d P95=%s n=%d",
				scorer != nil, matched, expected, evidence, expected, falsePositives, negatives, irrelevant, hits, retries, len(assessment), p95, len(durations))
		})
	}
}

type localScorer struct{ docs map[string][]float32 }

func (s *localScorer) Scores(ctx context.Context, q string, docs []semantic.Doc) ([]float64, error) {
	var missing []string
	for _, d := range docs {
		if _, ok := s.docs[d.Text]; !ok {
			missing = append(missing, d.Text)
			s.docs[d.Text] = nil
		}
	}
	for len(missing) > 0 {
		n := min(semantic.Batch, len(missing))
		rows, err := (semantic.Client{}).Embed(ctx, missing[:n])
		if err != nil {
			return nil, fmt.Errorf("warm documents: %w", err)
		}
		for i, key := range missing[:n] {
			s.docs[key] = rows[i]
		}
		missing = missing[n:]
	}
	out := make([]float64, len(docs))
	if q == "" {
		return out, nil
	}
	rows, err := (semantic.Client{}).Embed(ctx, []string{q})
	if err != nil {
		return nil, err
	}
	for i, d := range docs {
		var dot, a, b float64
		for j, x := range rows[0] {
			v := s.docs[d.Text][j]
			dot += float64(x) * float64(v)
			a += float64(x) * float64(x)
			b += float64(v) * float64(v)
		}
		out[i] = dot / math.Sqrt(a*b)
	}
	return out, nil
}
