package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"personal-agent/internal/memory"
	"personal-agent/internal/semantic"
)

// Similar wording may express the opposite fact. Only nominate a candidate;
// never change the existing topic on the strength of cosine similarity.
func (s *Store) guard(ctx context.Context, m memory.Item) memory.Item {
	if m.Validate() != nil {
		return m
	}
	items, e := s.List(ctx)
	if e != nil {
		return m
	}
	var docs []semantic.Doc
	for _, other := range items {
		if other.Status != "active" || other.Kind != m.Kind || other.Scope != m.Scope {
			continue
		}
		if other.Topic == m.Topic {
			return m
		} // Exact topic handled transactionally by upsert.
		docs = append(docs, other.Document())
	}
	if len(docs) == 0 {
		return m
	}
	sub, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	values, e := s.Scores(sub, m.Document().Text, docs)
	if e != nil {
		m.Status = "pending"
		m.Source += " · 相似性待核对"
		return m
	}
	best := -1
	for j, v := range values {
		if v >= .76 && (best == -1 || v > values[best]) {
			best = j
		}
	}
	if best >= 0 {
		m.Source += fmt.Sprintf(" · 可能与 [%d] 重复或冲突", docs[best].MemoryID)
		m.Status = "pending"
	}
	return m
}

// Merge is an explicit local operation. Both records must be in the same
// project and category. The first ID is the canonical active topic.
func (s *Store) Merge(ctx context.Context, project string, keep, other int64, combined string) (memory.Item, error) {
	var result memory.Item
	invalid := errors.New("仅能合并当前范围、同类型的两条不同记忆，第一条须有效")
	if keep == other {
		return result, invalid
	}
	if project == "" {
		project = memory.Global
	}
	err := s.change(ctx, func(ctx context.Context, tx pgx.Tx) error {
		load := func(id int64) (memory.Item, error) {
			return scanMemory(tx.QueryRow(ctx, "SELECT "+fields+" FROM agent.memories WHERE id=$1 AND scope=$2 AND status IN ('active','pending') AND (expires_at IS NULL OR expires_at>now()) FOR UPDATE", id, project))
		}
		a, e := load(keep)
		if e != nil {
			return invalid
		}
		b, e := load(other)
		if e != nil || a.Kind != b.Kind || a.Status != "active" {
			return invalid
		}
		if strings.TrimSpace(combined) == "" && a.Value != b.Value {
			return errors.New("两条内容不同，请用 /merge 保留编号 另一编号 | 合并后的内容")
		}
		if combined != "" {
			a.Value = strings.TrimSpace(combined)
		}
		if e = a.Validate(); e != nil {
			return e
		}
		if _, e = tx.Exec(ctx, "UPDATE agent.memories SET status='replaced' WHERE id IN ($1,$2)", keep, other); e != nil {
			return e
		}
		result, e = scanMemory(tx.QueryRow(ctx, "INSERT INTO agent.memories(kind,scope,topic,content,status,source,expires_at) VALUES($1,$2,$3,$4,'active',$5,$6) RETURNING "+fields, a.Kind, a.Scope, a.Topic, a.Value, fmt.Sprintf("合并 [%d] [%d]", keep, other), a.Expires))
		return e
	})
	return result, err
}
