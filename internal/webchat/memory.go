package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// Long-term memory is owner-scoped, encrypted at rest like turns, and never
// stays in the owner scope. Categories and provenance are sealed with the text.
const (
	memoryContentRunes = 2000
	memoryStoreLimit   = 200
	memoryPromptCount  = 5
	rememberAnswer     = "已记住这条信息。"
)

type memoryEntry struct {
	Kind         string    `json:"kind,omitempty"`
	ID           string    `json:"id"`
	Content      string    `json:"content"`
	Conversation string    `json:"conversation_id,omitempty"`
	Created      time.Time `json:"created_at"`
	Updated      time.Time `json:"updated_at"`
}

type memoryRequest struct {
	Kind         string `json:"kind,omitempty"`
	Content      string `json:"content"`
	Conversation string `json:"conversation_id"`
}

type memoryPayload struct {
	Kind         string `json:"kind,omitempty"`
	Content      string `json:"content"`
	Conversation string `json:"conversation_id,omitempty"`
}

func memoryBinding(owner int64, id string) []byte {
	return []byte(fmt.Sprintf("webchat/memory/v1/%d/%s", owner, id))
}

func memoryContentOK(content string) bool {
	n := utf8.RuneCountInString(content)
	return n >= 1 && n <= memoryContentRunes
}

// rememberText recognizes a leading "/remember" command. Anything else,
// including "/remember" with no content or a different prefix, stays a normal
// chat message for the model.
func rememberText(message string) (string, bool) {
	const prefix = "/remember"
	trimmed := strings.TrimLeftFunc(message, unicode.IsSpace)
	if !strings.HasPrefix(trimmed, prefix) {
		return "", false
	}
	rest := trimmed[len(prefix):]
	if rest != "" {
		if r, _ := utf8.DecodeRuneInString(rest); !unicode.IsSpace(r) {
			return "", false
		}
	}
	text := strings.TrimSpace(rest)
	if !memoryContentOK(text) {
		return "", false
	}
	return text, true
}

func (s *store) addMemory(ctx context.Context, owner int64, content, conversation string) (memoryEntry, error) {
	return s.saveMemory(ctx, owner, "", memoryRequest{Content: content, Conversation: conversation})
}

func memoryKind(kind string) string {
	switch kind {
	case "", "note":
		return "note"
	case "profile", "preference", "episode":
		return kind
	default:
		return ""
	}
}

func (s *store) saveMemory(ctx context.Context, owner int64, id string, q memoryRequest) (memoryEntry, error) {
	q.Content = strings.TrimSpace(q.Content)
	if err := checkMemory(q); err != nil {
		return memoryEntry{}, err
	}
	kind := memoryKind(q.Kind)
	if id != "" {
		return s.editMemory(ctx, owner, id, q.Content, kind)
	}
	content, conversation := q.Content, q.Conversation

	id = randomID()
	plain, err := json.Marshal(memoryPayload{Kind: kind, Content: content, Conversation: conversation})
	if err != nil {
		return memoryEntry{}, err
	}
	data := s.aead.Seal(nil, nil, plain, memoryBinding(owner, id))
	var entry memoryEntry
	entry.ID, entry.Content, entry.Conversation, entry.Kind = id, content, conversation, kind
	err = s.scoped(ctx, owner, func(tx pgx.Tx) error {
		if conversation != "" {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM webchat.conversations WHERE owner_id=$1 AND id=$2)`, owner, conversation).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return errInvalid
			}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO webchat.memories(owner_id,id,payload) VALUES($1,$2,$3)
            RETURNING created_at,updated_at`, owner, id, data).Scan(&entry.Created, &entry.Updated); err != nil {
			return err
		}
		// Bound retained copies per owner, newest first.
		_, err := tx.Exec(ctx, `DELETE FROM webchat.memories WHERE owner_id=$1 AND id IN
            (SELECT id FROM webchat.memories WHERE owner_id=$1 ORDER BY created_at DESC OFFSET $2)`, owner, memoryStoreLimit)
		return err
	})
	return entry, err
}

func (s *store) editMemory(ctx context.Context, owner int64, id, content, kind string) (memoryEntry, error) {
	if !validID.MatchString(id) {
		return memoryEntry{}, errMissing
	}
	m := memoryEntry{ID: id, Content: content, Kind: kind}
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		var old []byte
		err := tx.QueryRow(ctx, `SELECT payload,created_at FROM webchat.memories WHERE owner_id=$1 AND id=$2 FOR UPDATE`, owner, id).Scan(&old, &m.Created)
		if errors.Is(err, pgx.ErrNoRows) {
			return errMissing
		}
		if err != nil {
			return err
		}
		plain, err := s.aead.Open(nil, nil, old, memoryBinding(owner, id))
		if err != nil {
			return err
		}
		var payload memoryPayload
		if err = json.Unmarshal(plain, &payload); err != nil {
			return err
		}
		m.Conversation = payload.Conversation
		plain, err = json.Marshal(memoryPayload{Kind: kind, Content: content, Conversation: m.Conversation})
		if err != nil {
			return err
		}
		sealed := s.aead.Seal(nil, nil, plain, memoryBinding(owner, id))
		return tx.QueryRow(ctx, `UPDATE webchat.memories SET payload=$3,updated_at=now() WHERE owner_id=$1 AND id=$2 RETURNING updated_at`, owner, id, sealed).Scan(&m.Updated)
	})
	return m, err
}

func (s *store) memories(ctx context.Context, owner int64) ([]memoryEntry, error) {
	result := []memoryEntry{}
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id,payload,created_at,updated_at FROM webchat.memories
            WHERE owner_id=$1 ORDER BY updated_at DESC, id LIMIT $2`, owner, memoryStoreLimit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m memoryEntry
			var payload []byte
			if err := rows.Scan(&m.ID, &payload, &m.Created, &m.Updated); err != nil {
				return err
			}
			plain, err := s.aead.Open(nil, nil, payload, memoryBinding(owner, m.ID))
			if err != nil {
				return err
			}
			var p memoryPayload
			if err := json.Unmarshal(plain, &p); err != nil {
				return err
			}
			m.Content, m.Conversation, m.Kind = p.Content, p.Conversation, memoryKind(p.Kind)
			result = append(result, m)
		}
		return rows.Err()
	})
	return result, err
}

func (s *store) removeMemory(ctx context.Context, owner int64, id string) error {
	return s.scoped(ctx, owner, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM webchat.memories WHERE owner_id=$1 AND id=$2`, owner, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errMissing
		}
		return nil
	})
}

// memoryTerms splits the question into matchable terms. Unsegmented CJK text
// has no whitespace, so Han-containing fields also contribute character
// bigrams; latin words stay whole to avoid noisy partial matches.
func memoryTerms(question string) []string {
	seen := map[string]struct{}{}
	var terms []string
	fields := strings.FieldsFunc(strings.ToLower(question), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r)
	})
	for _, field := range fields {
		runes := []rune(field)
		if len(runes) < 2 {
			continue
		}
		add := func(term string) {
			if _, ok := seen[term]; !ok && len(terms) < 4096 {
				seen[term] = struct{}{}
				terms = append(terms, term)
			}
		}
		add(string(runes))
		han := false
		for _, r := range runes {
			if unicode.Is(unicode.Han, r) {
				han = true
				break
			}
		}
		if han {
			for i := 0; i+1 < len(runes); i++ {
				add(string(runes[i : i+2]))
			}
		}
	}
	return terms
}

// rankMemories scores entries by shared terms with the question and returns
// the most relevant few, newest first on ties. No match means no injection.
func rankMemories(entries []memoryEntry, question string, limit int) []memoryEntry {
	terms := memoryTerms(question)
	if len(terms) == 0 || limit <= 0 {
		return nil
	}
	type scored struct {
		entry memoryEntry
		score int
	}
	var hits []scored
	for _, e := range entries {
		content := strings.ToLower(e.Content)
		score := 0
		for _, term := range terms {
			if strings.Contains(content, term) {
				score++
			}
		}
		if score > 0 {
			hits = append(hits, scored{e, score})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].entry.Created.After(hits[j].entry.Created)
	})
	result := []memoryEntry{}
	for i, h := range hits {
		if i >= limit {
			break
		}
		result = append(result, h.entry)
	}
	return result
}

func personalMemories(entries []memoryEntry, question string, limit int) []memoryEntry {
	if limit <= 0 {
		return nil
	}
	out := make([]memoryEntry, 0, limit)
	seen := map[string]bool{}
	for _, entry := range entries {
		if entry.Kind == "preference" {
			out = append(out, entry)
			seen[entry.ID] = true
			if len(out) >= min(limit, 2) {
				break
			}
		}
	}
	for _, entry := range rankMemories(entries, question, limit) {
		if len(out) >= limit {
			break
		}
		if !seen[entry.ID] {
			out = append(out, entry)
		}
	}
	return out
}

func memoryChangeRequested(question string) bool {
	q := strings.TrimSpace(strings.ToLower(question))
	for _, prefix := range []string{"记住", "请记住", "帮我记住", "请帮我记住", "记一下", "以后请", "以后不用提醒", "以后别提醒", "以后不再提醒", "忘记", "请忘记", "帮我忘记", "忘掉", "帮我忘掉", "别再提", "以后别再提", "不要再提", "删除这条记忆", "清除这条记忆", "更新记忆", "请更新记忆", "更正记忆", "remember ", "please remember ", "forget ", "please forget ", "delete this memory", "update my memory", "correct my memory"} {
		if strings.HasPrefix(q, prefix) {
			return true
		}
	}
	return false
}

func memoryRecallRequested(question string) bool {
	q := strings.TrimSpace(strings.ToLower(question))
	for _, phrase := range []string{"上次", "之前聊", "回顾记忆", "你记得", "继续上次", "接着上次", "刚才说", "刚才聊", "昨天说", "之前说的", "上次说到", "我们之前", "where we left", "last time", "what do you remember", "continue where"} {
		if strings.Contains(q, phrase) {
			return true
		}
	}
	return false
}

func readMemoryBody(w http.ResponseWriter, r *http.Request, v any) error {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return errInvalid
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil || dec.Decode(new(any)) != io.EOF {
		return errInvalid
	}
	return nil
}

func checkMemory(q memoryRequest) error {
	q.Content = strings.TrimSpace(q.Content)
	if !memoryContentOK(q.Content) || memoryKind(q.Kind) == "" || q.Conversation != "" && !validID.MatchString(q.Conversation) {
		return errInvalid
	}
	return nil
}

func (s *server) memories(w http.ResponseWriter, r *http.Request) {
	owner, err := s.authorize(r)
	if err != nil {
		reply(w, status(err), nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	id := r.PathValue("id")
	var data any
	switch {
	case r.Method == "POST":
		var q memoryRequest
		if err = readMemoryBody(w, r, &q); err != nil {
			break
		}
		if err = checkMemory(q); err != nil {
			break
		}
		if st, ok := s.store.(*store); ok {
			if id != "" && q.Conversation != "" {
				err = errInvalid
				break
			}
			data, err = st.saveMemory(ctx, owner, id, q)
		} else if id == "" && q.Kind == "" {
			data, err = s.store.addMemory(ctx, owner, strings.TrimSpace(q.Content), q.Conversation)
		} else {
			err = errInvalid
		}
	case r.Method == "DELETE":
		if !validID.MatchString(id) {
			err = errMissing
			break
		}
		err = s.store.removeMemory(ctx, owner, id)
		if err == nil {
			w.WriteHeader(204)
			return
		}
	case r.Method == "GET" || r.Method == "HEAD":
		data, err = s.store.memories(ctx, owner)
	default:
		err = errInvalid
	}
	reply(w, status(err), data)
}
