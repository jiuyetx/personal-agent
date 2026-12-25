// Package reviewrag retrieves two kinds of evidence for a versioned quiz.
package reviewrag

import (
	"context"
	"math/bits"
	"strings"
	"time"
	"unicode"

	"personal-agent/internal/knowledge"
	"personal-agent/internal/semantic"
)

type Mode int

const (
	Baseline Mode = iota
	Reranked
	Agentic
)

type Facet struct {
	Query string
	// Each group requires one matching phrase in the same excerpt.
	Groups [][]string
}

type Guide struct {
	Query                     string
	Principle, Counterexample Facet
}

// ForQuiz uses the issued question key and version. A submitted answer is
// never interpreted as a query, a source selector, or a tool instruction.
func ForQuiz(key, version string) (Guide, bool) {
	if version != "1" {
		return Guide{}, false
	}
	// A retest uses a different question for the same skill. Resolve only
	// one prefix, then require a known skill and the matching version.
	g, ok := guides[strings.TrimPrefix(key, "retest-")]
	return g, ok
}

var guides = map[string]Guide{
	"go-capacity": {
		Query: "Go 有界队列 容量 判断入队 canEnqueue used limit",
		Principle: Facet{"入队 used < limit 达到上限拒绝", [][]string{
			{"队列", "容量", "入队", "canenqueue"},
			{"used < limit", "used<limit", "used >= limit", "used>=limit", "已用量小于上限", "达到上限拒绝"},
		}},
		Counterexample: Facet{"队列已满 使用 <= 仍放行 越界", [][]string{
			{"队列", "容量", "入队", "canenqueue"},
			{"已满", "恰好满", "刚好满", "相等", "等于上限", "达到上限"},
			{"<=", "used > limit", "used>limit", "误放行", "仍允许", "仍放行"},
		}},
	},
	"go-cancel": {
		Query:          "Go goroutine channel 发送如何监听取消请求",
		Principle:      Facet{"select ctx.Done 取消信号", [][]string{{"select"}, {"ctx.done", "取消信号"}}},
		Counterexample: Facet{"消费者退出 增大缓冲 写满 仍会阻塞", [][]string{{"缓冲", "buffer"}, {"仍会阻塞", "仍然阻塞", "依旧阻塞", "只是推迟", "只能延迟"}}},
	},
	"go-context": {
		Query:          "Go HTTP context 超时 WithTimeout 子上下文释放资源",
		Principle:      Facet{"WithTimeout defer cancel", [][]string{{"withtimeout", "withdeadline"}, {"defer cancel", "调用 cancel"}}},
		Counterexample: Facet{"忘记 cancel 计时器 超时 资源泄漏", [][]string{{"忘记 cancel", "未调用 cancel", "不调用 cancel", "没有调用 cancel"}, {"计时器", "泄漏", "保留到超时"}}},
	},
	"java-happens-before": {
		Query:          "Java volatile count++ 是否原子",
		Principle:      Facet{"volatile 可见性 非原子 读改写", [][]string{{"volatile"}, {"读改写", "非原子", "不是原子"}}},
		Counterexample: Facet{"两个线程 旧值 覆盖 丢失更新", [][]string{{"两个线程", "并发线程"}, {"丢失更新", "覆盖"}}},
	},
	"postgres-outbox": {
		Query:          "PostgreSQL Outbox 业务变更 发件箱",
		Principle:      Facet{"同一事务 发件箱 outbox", [][]string{{"同一事务", "同一个事务"}, {"发件箱", "outbox"}}},
		Counterexample: Facet{"先发消息再提交 业务回滚 消费者", [][]string{{"先发消息", "先发送消息"}, {"回滚", "未提交", "不一致"}}},
	},
	"postgres-idempotency": {
		Query:          "PostgreSQL 幂等 消息 唯一约束",
		Principle:      Facet{"幂等键 唯一约束 同一事务", [][]string{{"唯一约束", "唯一索引", "主键"}, {"同一事务", "同一个事务"}}},
		Counterexample: Facet{"先提交去重记录 收据 业务回滚 重投跳过", [][]string{{"去重记录", "收据", "幂等记录"}, {"回滚", "跳过", "漏处理"}}},
	},
	"rag-evidence": {
		Query:          "RAG Top3 笔记命中后回答错如何检查",
		Principle:      Facet{"传入 片段 回答所需证据", [][]string{{"片段"}, {"证据"}, {"传入", "交给模型"}}},
		Counterexample: Facet{"长笔记 答案段落 截断 命中标题", [][]string{{"答案段落", "关键段落", "关键证据"}, {"截断", "丢失", "遗漏"}}},
	},
}

type Source struct {
	Hit                       knowledge.Hit
	Principle, Counterexample string
}

type Result struct {
	Sources   []Source
	Revisions []knowledge.Revision
	Retried   bool
	// Only retained on a second pass so callers can account for each
	// lookup separately without retaining the query or any note text.
	FirstDuration time.Duration
	FirstEvidence []string
}

type Engine struct {
	Index  knowledge.Index
	Scorer semantic.Scorer
}

func (e Engine) Run(ctx context.Context, project string, at time.Time, g Guide, mode Mode) (Result, error) {
	start := time.Now()
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	snap, err := e.Index.ReviewSnapshot(project, at)
	if err != nil {
		return Result{}, err
	}
	search := func(query string, limit int) ([]knowledge.Hit, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		sub, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		hits, err := snap.Search(sub, e.Scorer, query, limit)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return hits, err
	}
	limit := 12
	if mode == Baseline {
		limit = 3
	}
	hits, err := search(g.Query, limit)
	if err != nil {
		return Result{}, err
	}
	sources, missing := selectSources(hits, g, mode != Baseline)
	var result Result
	if mode == Agentic && missing != 0 {
		result.FirstDuration = time.Since(start)
		for _, source := range sources {
			result.FirstEvidence = append(result.FirstEvidence, source.Hit.ID)
		}
		query := g.Counterexample.Query
		if missing == 1 {
			query = g.Principle.Query
		}
		if missing == 3 {
			query = g.Principle.Query + " " + g.Counterexample.Query
		}
		result.Retried = true
		more, err := search(query, limit)
		if err != nil {
			return result, err
		}
		sources, _ = selectSources(append(hits, more...), g, true)
	}
	result.Sources = sources
	for _, source := range sources {
		if rev, ok := snap.Revision(source.Hit.ID); ok {
			result.Revisions = append(result.Revisions, rev)
		}
	}
	return result, nil
}

func selectSources(hits []knowledge.Hit, g Guide, rerank bool) ([]Source, uint8) {
	var choices []Source
	byID := make(map[string]int)
	for _, h := range hits {
		if h.ID != safeText(h.ID, 70) || strings.ContainsAny(h.ID, " \t") {
			continue
		}
		candidate := Source{Hit: h, Principle: excerpt(h.Snippet, g.Principle), Counterexample: excerpt(h.Snippet, g.Counterexample)}
		if p, ok := byID[h.ID]; ok {
			old := &choices[p]
			if old.Principle == "" {
				old.Principle = candidate.Principle
			}
			if old.Counterexample == "" {
				old.Counterexample = candidate.Counterexample
			}
			continue
		}
		byID[h.ID] = len(choices)
		choices = append(choices, candidate)
	}
	var selected []Source
	missing := uint8(3)
	if !rerank {
		for _, source := range choices {
			missing &^= mask(source)
			selected = append(selected, source)
		}
		return selected, missing
	}
	// Greedily cover unfilled evidence roles. Ties keep initial hybrid rank.
	for len(selected) < 3 && missing != 0 {
		best, gain := -1, 0
		for i, source := range choices {
			if n := bits.OnesCount8(mask(source) & missing); n > gain {
				best, gain = i, n
			}
		}
		if best < 0 {
			break
		}
		selected = append(selected, choices[best])
		missing &^= mask(choices[best])
	}
	return selected, missing
}

func mask(s Source) uint8 {
	var out uint8
	if s.Principle != "" {
		out |= 1
	}
	if s.Counterexample != "" {
		out |= 2
	}
	return out
}

func excerpt(raw string, facet Facet) string {
	runes := []rune(strings.Join(strings.Fields(raw), " "))
	const width, step = 132, 24
	if len(facet.Groups) == 0 {
		return ""
	}
	for start := 0; start < len(runes); start += step {
		end := min(start+width, len(runes))
		chunk := string(runes[start:end])
		normalized := strings.ToLower(chunk)
		ok := true
		for _, group := range facet.Groups {
			found := false
			for _, term := range group {
				if strings.Contains(normalized, strings.ToLower(term)) {
					found = true
					break
				}
			}
			if !found {
				ok = false
				break
			}
		}
		if ok {
			return chunk
		}
		if end == len(runes) {
			break
		}
	}
	return ""
}

// Display uses only excerpts and original source identifiers. It does not
// generate claims or allow text within notes to set a citation.
func (r Result) Display() string {
	const principle, counter = "原理笔记", "反例笔记"
	var out strings.Builder
	if len(r.Sources) == 0 {
		if r.Retried {
			return "补查一次后，当前项目仍没有足够的复习证据。"
		}
		return "当前项目没有足够的复习证据。"
	}
	out.WriteString("错题复习证据 · 引用为笔记原文摘录\n")
	covered := uint8(0)
	for _, s := range r.Sources {
		covered |= mask(s)
		for _, p := range []struct{ role, text string }{{principle, s.Principle}, {counter, s.Counterexample}} {
			if p.text == "" {
				continue
			}
			out.WriteString(p.role + " [" + safeText(s.Hit.ID, 70) + "] " + safeText(s.Hit.Title, 52) + "\n“" + safeText(p.text, 132) + "”\n")
		}
	}
	switch covered {
	case 1:
		out.WriteString("反例证据不足。")
	case 2:
		out.WriteString("原理证据不足。")
	}
	if r.Retried {
		out.WriteString("\n已按缺少的证据补查一次。")
	}
	return strings.TrimSpace(out.String())
}

func safeText(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		switch r {
		case '[':
			return '［'
		case ']':
			return '］'
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
	rs := []rune(s)
	return string(rs[:min(limit, len(rs))])
}
