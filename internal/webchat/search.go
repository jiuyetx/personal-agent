package webchat

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// Search runs inside the owner-scoped transaction. Turn payloads are
// encrypted, so matching happens after decryption on a bounded window of the
// most recently updated conversations rather than in SQL.
type searchHit struct {
	Conversation string    `json:"conversation_id"`
	Title        string    `json:"title"`
	Revision     int64     `json:"revision"`
	Field        string    `json:"field"`
	Snippet      string    `json:"snippet"`
	Updated      time.Time `json:"updated_at"`
}

const (
	searchScanLimit   = 2000
	searchHitLimit    = 50
	searchPerConv     = 3
	searchSnippetSpan = 48
	searchQueryLimit  = 512
)

func hitSnippet(text, needle string) (string, bool) {
	lower := strings.ToLower(text)
	needle = strings.ToLower(needle)
	idx := strings.Index(lower, needle)
	if idx < 0 {
		return "", false
	}
	runes := []rune(text)
	center := utf8.RuneCountInString(lower[:idx])
	center = min(center, len(runes))
	width := utf8.RuneCountInString(needle)
	start := max(0, center-searchSnippetSpan)
	end := min(len(runes), center+width+searchSnippetSpan)
	snippet := string(runes[start:end])
	if start > 0 {
		snippet = "…" + snippet
	}
	if end < len(runes) {
		snippet += "…"
	}
	return snippet, true
}

func (s *store) search(ctx context.Context, owner int64, query string) ([]searchHit, error) {
	needle := strings.TrimSpace(query)
	if needle == "" || len(needle) > searchQueryLimit {
		return nil, errInvalid
	}
	hits := []searchHit{}
	titles := map[string]string{}
	perConv := map[string]int{}
	needed := map[string]bool{}
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT t.conversation_id,t.revision,t.payload,c.updated_at
            FROM webchat.turns t
            JOIN webchat.conversations c ON c.owner_id=t.owner_id AND c.id=t.conversation_id
            WHERE t.owner_id=$1
            ORDER BY c.updated_at DESC, t.revision DESC
            LIMIT $2`, owner, searchScanLimit)
		if err != nil {
			return err
		}
		for rows.Next() {
			var conv string
			var rev int64
			var payload []byte
			var updated time.Time
			if err := rows.Scan(&conv, &rev, &payload, &updated); err != nil {
				rows.Close()
				return err
			}
			plain, err := s.aead.Open(nil, nil, payload, binding(owner, conv, rev))
			if err != nil {
				rows.Close()
				return err
			}
			var t turn
			if err := json.Unmarshal(plain, &t); err != nil {
				rows.Close()
				return err
			}
			t.Revision = rev
			if rev == 1 {
				titles[conv] = conversationTitle(t.Question)
			}
			for _, f := range []struct{ name, text string }{{"question", t.Question}, {"answer", t.Answer}} {
				if perConv[conv] >= searchPerConv || len(hits) >= searchHitLimit {
					break
				}
				if snippet, ok := hitSnippet(f.text, needle); ok {
					hits = append(hits, searchHit{Conversation: conv, Revision: rev, Field: f.name, Snippet: snippet, Updated: updated})
					perConv[conv]++
				}
			}
			if len(hits) >= searchHitLimit {
				break
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, h := range hits {
			if _, ok := titles[h.Conversation]; !ok {
				needed[h.Conversation] = true
			}
		}
		if len(needed) == 0 {
			return nil
		}
		ids := make([]string, 0, len(needed))
		for id := range needed {
			ids = append(ids, id)
		}
		trows, err := tx.Query(ctx, `SELECT conversation_id,payload FROM webchat.turns
            WHERE owner_id=$1 AND revision=1 AND conversation_id=ANY($2)`, owner, ids)
		if err != nil {
			return err
		}
		defer trows.Close()
		for trows.Next() {
			var conv string
			var payload []byte
			if err := trows.Scan(&conv, &payload); err != nil {
				return err
			}
			plain, err := s.aead.Open(nil, nil, payload, binding(owner, conv, 1))
			if err != nil {
				return err
			}
			var t turn
			if err := json.Unmarshal(plain, &t); err != nil {
				return err
			}
			titles[conv] = conversationTitle(t.Question)
		}
		return trows.Err()
	})
	if err != nil {
		return nil, err
	}
	for i := range hits {
		hits[i].Title = titles[hits[i].Conversation]
		if hits[i].Title == "" {
			hits[i].Title = "未命名对话"
		}
	}
	return hits, nil
}

// The timeline keeps scanning older encrypted turns through a cursor. Each
// request bounds decryption work, including when no turn matches.
type timelineSearchPage struct {
	Hits   []searchHit `json:"hits"`
	Before string      `json:"before,omitempty"`
}

func (s *store) searchTimeline(ctx context.Context, owner int64, needle string, cursor *timelineCursor) (timelineSearchPage, error) {
	const scanSize = 500
	out := timelineSearchPage{Hits: []searchHit{}}
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		query := `SELECT timeline_at,conversation_id,revision,payload FROM webchat.turns WHERE owner_id=$1`
		args := []any{owner}
		if cursor != nil {
			query += " AND (timeline_at,conversation_id,revision) < ($2,$3,$4)"
			args = append(args, time.UnixMicro(cursor.At), cursor.ID, cursor.Revision)
		}
		rows, err := tx.Query(ctx, query+" ORDER BY timeline_at DESC,conversation_id DESC,revision DESC LIMIT 501", args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		var previous timelineCursor
		for i := 0; rows.Next(); i++ {
			if i == scanSize || len(out.Hits) == 30 {
				out.Before = previous.encode()
				break
			}
			var at time.Time
			key := timelineCursor{Kind: "turn"}
			var sealed []byte
			if err := rows.Scan(&at, &key.ID, &key.Revision, &sealed); err != nil {
				return err
			}
			key.At = at.UnixMicro()
			previous = key
			plain, err := s.aead.Open(nil, nil, sealed, binding(owner, key.ID, key.Revision))
			if err != nil {
				return err
			}
			var value turn
			if err := json.Unmarshal(plain, &value); err != nil {
				return err
			}
			field := "question"
			snippet, ok := hitSnippet(value.Question, needle)
			if !ok {
				field = "answer"
				snippet, ok = hitSnippet(value.Answer, needle)
			}
			if ok {
				out.Hits = append(out.Hits, searchHit{Conversation: key.ID, Revision: key.Revision,
					Title: conversationTitle(value.Question), Field: field, Snippet: snippet, Updated: at})
			}
		}
		return rows.Err()
	})
	return out, err
}
