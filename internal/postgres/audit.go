package postgres

import (
	"context"
	"fmt"
	"strings"
	"time"

	"personal-agent/internal/semantic"
)

// MemoryAudit reports findings without mutating the original memories.
func (s *Store) MemoryAudit(parent context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 25*time.Second)
	defer cancel()
	var stale, pending int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE expires_at<=now()),
 count(*) FILTER (WHERE status='pending' AND (expires_at IS NULL OR expires_at>now()))
 FROM agent.memories WHERE status IN ('active','pending')`).Scan(&stale, &pending)
	if err != nil {
		return "", err
	}
	items, err := s.List(ctx)
	if err != nil {
		return "", err
	}
	var docs []semantic.Doc
	for _, item := range items {
		if item.Status == "active" && item.Validate() == nil {
			docs = append(docs, item.Document())
		}
	}
	// Give the model a small budget so unavailable embeddings still yield a
	// report based on exact comparisons and pending conflicts.
	scoreContext, stop := context.WithTimeout(ctx, 15*time.Second)
	_, embeddingErr := s.Scores(scoreContext, "", docs)
	stop()
	rows, err := s.pool.Query(ctx, `WITH eligible AS (
 SELECT id,scope,kind,topic,content,status, lower(regexp_replace(trim(content),'[[:space:]]+',' ','g')) AS normalized
 FROM agent.memories WHERE status IN ('active','pending') AND (expires_at IS NULL OR expires_at>now())
 ), compared AS (
 SELECT a.id first_id,b.id second_id,
 CASE
 WHEN a.normalized=b.normalized THEN '重复候选'
 WHEN a.topic=b.topic THEN '冲突候选'
 WHEN a.status='active' AND b.status='active' AND a.topic<>b.topic AND
   1-(x.embedding <=> y.embedding)>=0.76 THEN '相似内容，请核对'
 END AS finding
 FROM eligible a JOIN eligible b ON a.id<b.id AND a.scope=b.scope AND a.kind=b.kind
 LEFT JOIN agent.embeddings x ON x.memory_id=a.id
 LEFT JOIN agent.embeddings y ON y.memory_id=b.id
 )
 SELECT DISTINCT first_id,second_id,finding FROM compared WHERE finding IS NOT NULL ORDER BY first_id DESC,second_id DESC LIMIT 6`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var out strings.Builder
	fmt.Fprintf(&out, "记忆检查 · 已过期 %d 条 · 待确认 %d 条", stale, pending)
	if embeddingErr != nil {
		fmt.Fprint(&out, " · 向量覆盖不完整")
	}
	found := false
	for rows.Next() {
		var first, second int64
		var finding string
		if err = rows.Scan(&first, &second, &finding); err != nil {
			return "", err
		}
		fmt.Fprintf(&out, "\n- #%d 与 #%d · %s", first, second, finding)
		found = true
	}
	if !found {
		fmt.Fprint(&out, "\n当前未发现重复或冲突候选。")
	}
	return out.String(), rows.Err()
}
