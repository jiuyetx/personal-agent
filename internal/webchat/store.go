// Package webchat is independent of the personal agent's commands, tools,
// retrieval, memory extraction, queues, archive bridge and data store.
package webchat

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type conversation struct {
	Title    string    `json:"title"`
	ID       string    `json:"conversation_id"`
	Revision int64     `json:"revision"`
	Updated  time.Time `json:"updated_at"`
}

type turn struct {
	Revision             int64             `json:"revision"`
	Question             string            `json:"question"`
	Answer               string            `json:"answer"`
	Automatic            bool              `json:"automatic,omitempty"`
	Suggestions          []chatSuggestion  `json:"suggestions,omitempty"`
	SuggestionsDismissed bool              `json:"suggestions_dismissed,omitempty"`
	Choice               *suggestionChoice `json:"choice,omitempty"`
}

type storage interface {
	digestSetting(context.Context, int64, grantRecord, string) (digestStatus, error)
	listTasks(context.Context, int64) (taskList, error)
	taskDetail(context.Context, int64, string) (task, error)
	deleteTask(context.Context, int64, string) error
	setGrant(context.Context, int64, string, bool) error
	createTask(context.Context, *trace, int64, taskRequest) (task, error)
	act(context.Context, *trace, int64, string, taskAction) (task, error)
	list(context.Context, int64) ([]conversation, error)
	history(context.Context, int64, string, int64) ([]turn, error)
	appendTurn(context.Context, int64, string, turn) error
	remove(context.Context, int64, string) error
	search(context.Context, int64, string) ([]searchHit, error)
	memories(context.Context, int64) ([]memoryEntry, error)
	addMemory(context.Context, int64, string, string) (memoryEntry, error)
	removeMemory(context.Context, int64, string) error
}

var (
	errMissing  = errors.New("conversation not found")
	errConflict = errors.New("conversation changed")
)

type store struct {
	db        *pgxpool.Pool
	aead      cipher.AEAD
	socialKey []byte
}

func openStore(ctx context.Context, dsn string, key []byte) (*store, error) {
	if len(key) != 32 || dsn == "" {
		return nil, errors.New("missing database or 32-byte key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	socialKey, err := hkdf.Key(sha256.New, key, nil, "webchat/social-identity/v1", sha256.Size)
	if err != nil {
		return nil, err
	}
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	var isolated bool
	err = db.QueryRow(ctx, `
        SELECT current_user='pa_webchat' AND session_user=current_user
            AND current_database() ~ '^pa_webchat(_[a-z0-9]+)?$'
            AND to_regnamespace('agent') IS NULL
            AND NOT (rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb)
            AND NOT has_database_privilege(current_database(), 'CREATE')
            AND NOT has_schema_privilege('webchat','CREATE')
            AND NOT EXISTS (SELECT 1 FROM pg_auth_members WHERE member = r.oid)
            AND (SELECT count(*)=20 FROM pg_class
                 WHERE oid IN ('webchat.conversations'::regclass, 'webchat.turns'::regclass,
                    'webchat.grants'::regclass, 'webchat.tasks'::regclass, 'webchat.memories'::regclass, 'webchat.google_connections'::regclass,
                    'webchat.social_identities'::regclass, 'webchat.sessions'::regclass, 'webchat.mail_digests'::regclass,
                    'webchat.scheduled'::regclass, 'webchat.actions'::regclass, 'webchat.mail_rules'::regclass,
                    'webchat.goals'::regclass, 'webchat.knowledge_files'::regclass, 'webchat.workflows'::regclass, 'webchat.feed_reads'::regclass, 'webchat.followup_settings'::regclass,
                    'webchat.agent_events'::regclass, 'webchat.push_devices'::regclass, 'webchat.push_queue'::regclass)
                 AND relrowsecurity AND relforcerowsecurity AND relowner <> r.oid)
        FROM pg_roles r WHERE rolname=current_user`).Scan(&isolated)
	if err != nil || !isolated {
		db.Close()
		return nil, errors.New("webchat database isolation check failed")
	}
	return &store{db: db, aead: aead, socialKey: socialKey}, nil
}

// Scope lasts exactly one transaction, even when the pool reuses a connection.
func (s *store) scoped(ctx context.Context, owner int64, fn func(pgx.Tx) error) error {
	if owner <= 0 {
		return errMissing
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('webchat.owner_id', $1, true)", fmt.Sprint(owner)); err != nil {
			return err
		}
		return fn(tx)
	})
}

// Use the first question, never the latest reply. No plaintext title column or
// extra model call is needed, including for conversations created before this UI.
var titleLinks = regexp.MustCompile(`!?\[([^\]\n]*)\]\([^\n)]*\)`)

func conversationTitle(question string) string {
	text := strings.TrimSpace(titleLinks.ReplaceAllString(question, "$1"))
	if strings.HasPrefix(text, "```") {
		if _, body, ok := strings.Cut(text, "\n"); ok {
			text = body
		}
	}
	text = strings.TrimLeft(strings.Join(strings.Fields(text), " "), " #>")
	text = strings.Trim(text, " *`~")
	if text == "" {
		return "未命名对话"
	}
	const limit = 36
	runes := []rune(text)
	if len(runes) > limit {
		return strings.TrimSpace(string(runes[:limit])) + "…"
	}
	return text
}

func (s *store) list(ctx context.Context, owner int64) ([]conversation, error) {
	result := []conversation{}
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT c.id,c.revision,c.updated_at,t.payload
            FROM webchat.conversations c
            JOIN webchat.turns t ON t.owner_id=c.owner_id AND t.conversation_id=c.id AND t.revision=1
            WHERE c.owner_id=$1 ORDER BY c.updated_at DESC LIMIT 100`, owner)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c conversation
			var payload []byte
			if err := rows.Scan(&c.ID, &c.Revision, &c.Updated, &payload); err != nil {
				return err
			}
			plain, err := s.aead.Open(nil, nil, payload, binding(owner, c.ID, 1))
			var first struct {
				Question string `json:"question"`
			}
			c.Title = "未命名对话"
			if err == nil && json.Unmarshal(plain, &first) == nil {
				c.Title = conversationTitle(first.Question)
			}
			result = append(result, c)
		}
		return rows.Err()
	})
	return result, err
}

func binding(owner int64, id string, rev int64) []byte {
	return []byte(fmt.Sprintf("webchat/v1/%d/%s/%d", owner, id, rev))
}

func (s *store) history(ctx context.Context, owner int64, id string, before int64) ([]turn, error) {
	result := []turn{}
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		var err error
		result, err = s.historyTx(ctx, tx, owner, id, before)
		return err
	})
	return result, err
}

func (s *store) historyTx(ctx context.Context, tx pgx.Tx, owner int64, id string, before int64) ([]turn, error) {
	result := []turn{}
	rows, err := tx.Query(ctx, `SELECT revision,payload FROM (
            SELECT revision,payload FROM webchat.turns WHERE owner_id=$1 AND conversation_id=$2
            AND ($3::bigint=0 OR revision<$3) ORDER BY revision DESC LIMIT 20
            ) recent ORDER BY revision`, owner, id, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var rev int64
		var data []byte
		if err := rows.Scan(&rev, &data); err != nil {
			return nil, err
		}
		plain, err := s.aead.Open(nil, nil, data, binding(owner, id, rev))
		if err != nil {
			return nil, err
		}
		var t turn
		if err := json.Unmarshal(plain, &t); err != nil {
			return nil, err
		}
		t.Revision = rev
		result = append(result, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(result) == 0 {
		return nil, errMissing
	}
	return result, nil
}

// No transaction is held during inference. A concurrent append or delete
// invalidates the revision used to construct the model context.
func (s *store) appendTurn(ctx context.Context, owner int64, id string, t turn) error {
	return s.scoped(ctx, owner, func(tx pgx.Tx) error {
		return s.appendTurnTx(ctx, tx, owner, id, t)
	})
}

func (s *store) appendTurnTx(ctx context.Context, tx pgx.Tx, owner int64, id string, t turn) error {
	plain, err := json.Marshal(t)
	if err != nil {
		return err
	}
	data := s.aead.Seal(nil, nil, plain, binding(owner, id, t.Revision))
	if t.Revision == 1 {
		if _, err := tx.Exec(ctx, `INSERT INTO webchat.conversations(owner_id,id,revision) VALUES($1,$2,1)`, owner, id); err != nil {
			return err
		}
	} else {
		tag, err := tx.Exec(ctx, `UPDATE webchat.conversations SET revision=$3, updated_at=now()
                WHERE owner_id=$1 AND id=$2 AND revision=$3::bigint-1`, owner, id, t.Revision)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errConflict
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO webchat.turns(owner_id,conversation_id,revision,payload) VALUES ($1,$2,$3,$4)`, owner, id, t.Revision, data)
	return err
}

func (s *store) remove(ctx context.Context, owner int64, id string) error {
	return s.scoped(ctx, owner, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM webchat.conversations WHERE owner_id=$1 AND id=$2`, owner, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errMissing
		}
		return nil
	})
}
