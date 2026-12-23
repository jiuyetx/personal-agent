package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"personal-agent/internal/semantic"
	"time"
)

// Scores computes exact cosine similarities only for authorized, current source
// passages. Cache entries never hold raw text. An empty query only warms the cache.
func (s *Store) Scores(ctx context.Context, q string, docs []semantic.Doc) ([]float64, error) {
	scores := make([]float64, len(docs))
	if len(docs) == 0 {
		return scores, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	keys := digests(docs)
	existing, err := s.pool.Query(ctx, "SELECT digest FROM agent.embeddings WHERE digest=ANY($1::text[])", keys)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for existing.Next() {
		var k string
		if err = existing.Scan(&k); err != nil {
			existing.Close()
			return nil, err
		}
		seen[k] = true
	}
	if err = existing.Err(); err != nil {
		return nil, err
	}
	var missing []int
	for i, k := range keys {
		if !seen[k] {
			missing = append(missing, i)
			seen[k] = true
		}
	}
	for len(missing) > 0 {
		n := min(semantic.Batch, len(missing))
		ids := missing[:n]
		missing = missing[n:]
		texts := make([]string, n)
		for i, j := range ids {
			texts[i] = docs[j].Text
		}
		vectors, e := s.Embed.Embed(ctx, texts)
		if e != nil {
			return nil, e
		}
		batch := &pgx.Batch{}
		for i, j := range ids {
			data, _ := json.Marshal(vectors[i])
			batch.Queue(`INSERT INTO agent.embeddings(digest,memory_id,embedding)
 SELECT $1,NULLIF($2::bigint,0),$3::text::vector
 WHERE $2=0 OR EXISTS(SELECT 1 FROM agent.memories WHERE id=$2 AND status='active' AND (expires_at IS NULL OR expires_at>now()) FOR SHARE)
 ON CONFLICT DO NOTHING`, keys[j], docs[j].MemoryID, string(data))
		}
		if e = s.pool.SendBatch(ctx, batch).Close(); e != nil {
			return nil, e
		}
	}
	if q == "" {
		return scores, nil
	}
	vec, e := s.Embed.Embed(ctx, []string{q})
	if e != nil {
		return nil, e
	}
	v, _ := json.Marshal(vec[0])
	rows, e := s.pool.Query(ctx, `SELECT k.pos-1, 1-(e.embedding <=> $1::text::vector)
 FROM unnest($2::text[]) WITH ORDINALITY k(digest,pos) JOIN agent.embeddings e USING(digest)
 LEFT JOIN agent.memories m ON e.memory_id=m.id
 WHERE e.memory_id IS NULL OR (m.status='active' AND (m.expires_at IS NULL OR m.expires_at>now()))`, string(v), keys)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	for rows.Next() {
		var pos int
		var score float64
		if e = rows.Scan(&pos, &score); e != nil {
			return nil, e
		}
		scores[pos] = score
	}
	return scores, rows.Err()
}

func digests(docs []semantic.Doc) []string {
	keys := make([]string, len(docs))
	for i, d := range docs {
		keys[i] = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%s", semantic.Model, d.MemoryID, d.Text))))
	}

	return keys
}

// Refresh only receives the complete cloud snapshot, never a project query.
func (s *Store) Refresh(ctx context.Context, docs []semantic.Doc) error {
	if len(docs) == 0 {
		return nil
	}
	_, e := s.pool.Exec(ctx, `DELETE FROM agent.embeddings e WHERE
 (memory_id IS NULL AND NOT (digest=ANY($1::text[]))) OR
 (memory_id IS NOT NULL AND NOT EXISTS(SELECT 1 FROM agent.memories m WHERE m.id=e.memory_id AND status='active' AND (expires_at IS NULL OR expires_at>now())))`, digests(docs))
	if e != nil {
		return e
	}
	_, e = s.Scores(ctx, "", docs)
	return e
}
