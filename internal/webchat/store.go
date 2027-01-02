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
	InterestBrief        bool              `json:"interest_brief,omitempty"`
	Suggestions          []chatSuggestion  `json:"suggestions,omitempty"`
	SuggestionsDismissed bool              `json:"suggestions_dismissed,omitempty"`
	Choice               *suggestionChoice `json:"choice,omitempty"`
}

// Interest materials remain readable to the owner but are never forwarded to
// interactive, tool-enabled, recall or summary model contexts.
func isInterestTurn(t turn) bool {
	return t.InterestBrief || t.Automatic && strings.HasPrefix(t.Question, "个人兴趣简报 · ")
}

// isGreetingTurn identifies the synthetic first-run greeting seeded by
// ensureGreetingTx. It stays visible on the timeline UI, but is not real user
// history and must not force the first simple question onto the primary model.
func isGreetingTurn(t turn) bool {
	return t.Automatic && t.Question == greetingQuestion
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
	barkOwner int64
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
	var ready bool
	err = db.QueryRow(ctx, `SELECT
		(SELECT count(*)=3 FROM information_schema.columns WHERE table_schema='webchat' AND table_name='scheduled'
		 AND column_name IN ('interest_progress','interest_checked_at','interest_problem')
		 AND has_column_privilege('webchat.scheduled',column_name,'UPDATE'))
		AND EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema='webchat' AND table_name='agent_events'
		 AND column_name='interest_schedule_id' AND has_column_privilege('webchat.agent_events',column_name,'INSERT'))
		AND coalesce(has_function_privilege(to_regprocedure('webchat.claim_interest_scheduled(integer)'),'EXECUTE'),false)
		AND coalesce(has_function_privilege(to_regprocedure('webchat.claim_scheduled(integer)'),'EXECUTE'),false)
		AND coalesce(position('d.kind<>''interest_brief''' in pg_get_functiondef(to_regprocedure('webchat.claim_scheduled(integer)'))) > 0,false)
		AND coalesce(position('d.kind=''interest_brief''' in pg_get_functiondef(to_regprocedure('webchat.claim_interest_scheduled(integer)'))) > 0,false)
		AND EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='webchat.scheduled'::regclass AND conname='scheduled_kind_check'
		 AND position('interest_brief' in pg_get_constraintdef(oid))>0)`).Scan(&ready)
	if err != nil || !ready {
		db.Close()
		return nil, errors.New("webchat database migrations 019 and 020 and their privileges are required")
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

// ownerRows binds the authenticated owner both to the RLS transaction
// and to $1. CollectRows closes the cursor before the transaction ends.
func ownerRows[T any](ctx context.Context, s *store, owner int64, sql string, scan pgx.RowToFunc[T], args ...any) ([]T, error) {
	var out []T
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, append([]any{owner}, args...)...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scan)
		return err
	})
	return out, err
}

// Callers supply the original per-record binding, including the owner.
func (s *store) sealJSON(aad []byte, v any) ([]byte, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return s.aead.Seal(nil, nil, data, aad), nil
}

func (s *store) openJSON(aad, sealed []byte, dst any) error {
	data, err := s.aead.Open(nil, nil, sealed, aad)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, dst)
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
	return ownerRows(ctx, s, owner, `SELECT c.id,c.revision,c.updated_at,t.payload
            FROM webchat.conversations c
            JOIN webchat.turns t ON t.owner_id=c.owner_id AND t.conversation_id=c.id AND t.revision=1
            WHERE c.owner_id=$1 ORDER BY c.updated_at DESC LIMIT 100`, func(row pgx.CollectableRow) (conversation, error) {
		c := conversation{Title: "未命名对话"}
		var payload []byte
		if err := row.Scan(&c.ID, &c.Revision, &c.Updated, &payload); err != nil {
			return c, err
		}
		var first struct {
			Question string `json:"question"`
		}
		if s.openJSON(binding(owner, c.ID, 1), payload, &first) == nil {
			c.Title = conversationTitle(first.Question)
		}
		return c, nil
	})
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
	result, err := s.turnRange(ctx, tx, owner, id, 0, before, contextWindow)
	if err == nil && len(result) == 0 {
		return nil, errMissing
	}
	if err == nil && before == 0 && len(result) > 0 {
		last := &result[len(result)-1]
		if len(last.Suggestions) == 0 {
			var latest int64
			var dismissed bool
			qerr := tx.QueryRow(ctx, `SELECT c.revision, t.suggestions_dismissed
				FROM webchat.conversations c
				JOIN webchat.turns t ON t.owner_id=c.owner_id AND t.conversation_id=c.id AND t.revision=c.revision
				WHERE c.owner_id=$1 AND c.id=$2`, owner, id).Scan(&latest, &dismissed)
			if qerr == nil && latest == last.Revision && !dismissed {
				if pending := s.pendingSuggestionsTx(ctx, tx, owner, id, latest); len(pending) >= 2 {
					last.Suggestions = pending
				}
			}
		}
	}
	return result, err
}

// Read the latest turns between two exclusive bounds, oldest first.
// A zero upper bound means the current end of the conversation.
func (s *store) turnRange(ctx context.Context, tx pgx.Tx, owner int64, id string, after, before int64, limit int) ([]turn, error) {
	rows, err := tx.Query(ctx, `SELECT revision,payload FROM (
		SELECT revision,payload FROM webchat.turns WHERE owner_id=$1 AND conversation_id=$2
		AND revision>$3 AND ($4::bigint=0 OR revision<$4) ORDER BY revision DESC LIMIT $5
	) recent ORDER BY revision`, owner, id, after, before, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (turn, error) {
		var rev int64
		var data []byte
		var t turn
		if err := row.Scan(&rev, &data); err != nil {
			return t, err
		}
		err := s.openJSON(binding(owner, id, rev), data, &t)
		t.Revision = rev
		return t, err
	})
}

// No transaction is held during inference. A concurrent append or delete
// invalidates the revision used to construct the model context.
func (s *store) appendTurn(ctx context.Context, owner int64, id string, t turn) error {
	return s.scoped(ctx, owner, func(tx pgx.Tx) error {
		return s.appendTurnTx(ctx, tx, owner, id, t)
	})
}

func (s *store) appendTurnTx(ctx context.Context, tx pgx.Tx, owner int64, id string, t turn) error {
	data, err := s.sealJSON(binding(owner, id, t.Revision), t)
	if err != nil {
		return err
	}
	if t.Revision == 1 {
		if _, err := tx.Exec(ctx, `INSERT INTO webchat.conversations(owner_id,id,revision) VALUES($1,$2,1)`, owner, id); err != nil {
			return err
		}
		// Reset any pre-existing context_notes row for this deterministic ID
		// (e.g. recreated timeline conversation) using pa_webchat's existing
		// UPDATE privilege so stale summaries or SuggestionsRevision never leak.
		emptyNote, err := s.sealJSON(contextBinding(owner, id), contextNote{InterestFiltered: true})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE webchat.context_notes SET through_revision=0, payload=$3, updated_at=now()
			WHERE owner_id=$1 AND conversation_id=$2`, owner, id, emptyNote); err != nil {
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
	if _, err := tx.Exec(ctx, `INSERT INTO webchat.turns(owner_id,conversation_id,revision,payload) VALUES ($1,$2,$3,$4)`, owner, id, t.Revision, data); err != nil {
		return err
	}
	// Save the plan after creating its parent conversation in the same transaction.
	write, _ := ctx.Value(turnPlanWriteKey{}).(*turnPlanWrite)
	if write == nil || write.owner != owner || write.conv != id || write.revision != t.Revision {
		return nil
	}
	if write.plan != nil {
		return s.planSaveTx(ctx, tx, *write.plan)
	}
	if write.freshTaint {
		return s.planMarkTaintedTx(ctx, tx, owner, id, t.Revision, time.Time{})
	}
	return nil
}

// deleteOwned requires a single row to match both owner and ID. A
// different account's record is indistinguishable from an absent one.
func (s *store) deleteOwned(ctx context.Context, owner int64, id, query string) error {
	return s.scoped(ctx, owner, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, query, owner, id)
		if err == nil && tag.RowsAffected() != 1 {
			return errMissing
		}
		return err
	})
}

func (s *store) remove(ctx context.Context, owner int64, id string) error {
	return s.scoped(ctx, owner, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "DELETE FROM webchat.conversations WHERE owner_id=$1 AND id=$2", owner, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errMissing
		}
		emptyNote, err := s.sealJSON(contextBinding(owner, id), contextNote{InterestFiltered: true})
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE webchat.context_notes SET through_revision=0, payload=$3, updated_at=now()
			WHERE owner_id=$1 AND conversation_id=$2`, owner, id, emptyNote)
		return err
	})
}
