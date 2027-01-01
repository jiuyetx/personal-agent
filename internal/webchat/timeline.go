package webchat

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const timelinePageSize = 30

// This only supplies an ID. Every read and write remains scoped to the authenticated owner.
func timelineConversation(owner int64) string {
	hash := sha256.Sum256(fmt.Appendf(nil, "personal-agent/timeline/v1/%d", owner))
	return hex.EncodeToString(hash[:16])
}

type timelineCursor struct {
	At       int64
	ID       string
	Revision int64
	Kind     string
}

func (c timelineCursor) encode() string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeTimelineCursor(value string) (timelineCursor, error) {
	var c timelineCursor
	if len(value) > 256 {
		return c, errInvalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || json.Unmarshal(raw, &c) != nil || !validID.MatchString(c.ID) || c.At <= 0 ||
		c.Revision < 0 || (c.Kind != "turn" && c.Kind != "workflow" && c.Kind != "action" && c.Kind != "followup") {
		return timelineCursor{}, errInvalid
	}
	return c, nil
}

type timelineItem struct {
	Kind       string      `json:"kind"`
	Target     string      `json:"target"`
	At         int64       `json:"at"`
	LegacyTime bool        `json:"legacy_time,omitempty"`
	Turn       *turn       `json:"turn,omitempty"`
	Title      string      `json:"title,omitempty"`
	State      string      `json:"state,omitempty"`
	Followup   *agentEvent `json:"followup,omitempty"`
}

type timelinePage struct {
	Conversation string         `json:"conversation_id"`
	Items        []timelineItem `json:"items"`
	Before       string         `json:"before,omitempty"`
	After        string         `json:"after,omitempty"`
	More         bool           `json:"more"`
	Revision     int64          `json:"revision"`
	Focus        int64          `json:"focus_revision,omitempty"`
}

// Legacy clients depend on completed cards moving to the end. Clients
// with followups receive a separate message and keep the original card.
const workflowTimestamp = "coalesce(finished_at,created_at)"

const timelineRows = `
	SELECT timeline_at AS at, conversation_id AS id, revision, 'turn' AS kind, payload,
		legacy_time, suggestions_dismissed AS dismissed, '' AS title, '' AS state
	FROM webchat.turns WHERE owner_id=$1
	UNION ALL
	SELECT ` + workflowTimestamp + `,id,0,'workflow',CASE WHEN kind='personal_task' THEN payload END,false,false,kind,status
	FROM webchat.workflows WHERE owner_id=$1
	UNION ALL
	SELECT created_at,id,0,'action',NULL,false,false,summary,status
	FROM webchat.actions WHERE owner_id=$1`

const timelineFollowups = ` UNION ALL
	SELECT created_at,id,0,'followup',payload,false,false,'',selected::text
	FROM webchat.agent_events WHERE owner_id=$1 AND visible`

func (s *store) timeline(ctx context.Context, owner int64, cursor *timelineCursor, newer bool, anchor string, revision int64, followups bool) (timelinePage, error) {
	rowsSQL := timelineRows
	if followups {
		rowsSQL = strings.Replace(rowsSQL, workflowTimestamp, "created_at", 1) + timelineFollowups
	}
	out := timelinePage{Items: []timelineItem{}, Conversation: timelineConversation(owner)}
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		if err := s.ensureGreetingTx(ctx, tx, owner); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, "SELECT revision FROM webchat.conversations WHERE owner_id=$1 AND id=$2",
			owner, out.Conversation).Scan(&out.Revision)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		pendingSuggestions := s.pendingSuggestionsTx(ctx, tx, owner, out.Conversation, out.Revision)
		comparison, direction := "<", "DESC"
		if anchor != "" {
			var at time.Time
			var kind string
			query := "SELECT at,revision,kind FROM (" + rowsSQL + ") AS events WHERE id=$2"
			args := []any{owner, anchor}
			if revision > 0 {
				query += " AND revision=$3"
				args = append(args, revision)
			}
			err := tx.QueryRow(ctx, query+" ORDER BY at DESC,revision DESC,kind DESC LIMIT 1", args...).Scan(&at, &out.Focus, &kind)
			if errors.Is(err, pgx.ErrNoRows) {
				return errMissing
			}
			if err != nil {
				return err
			}
			// Include the destination as the newest item of this page.
			cursor = &timelineCursor{At: at.UnixMicro(), ID: anchor, Revision: out.Focus, Kind: kind}
			comparison = "<="
		}
		if newer {
			comparison, direction = ">", "ASC"
		}
		query := "SELECT at,id,revision,kind,payload,legacy_time,dismissed,title,state FROM (" + rowsSQL + ") AS events"
		args := []any{owner}
		if cursor != nil {
			query += " WHERE (at,id,revision,kind) " + comparison + " ($2,$3,$4,$5)"
			args = append(args, time.UnixMicro(cursor.At), cursor.ID, cursor.Revision, cursor.Kind)
		}
		query += fmt.Sprintf(" ORDER BY at %[1]s,id %[1]s,revision %[1]s,kind %[1]s LIMIT %d", direction, timelinePageSize+1)
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		var keys []timelineCursor
		for rows.Next() {
			if len(out.Items) == timelinePageSize {
				out.More = true
				break
			}
			var item timelineItem
			var key timelineCursor
			var at time.Time
			var sealed []byte
			var dismissed bool
			if err := rows.Scan(&at, &key.ID, &key.Revision, &key.Kind, &sealed, &item.LegacyTime,
				&dismissed, &item.Title, &item.State); err != nil {
				return err
			}
			key.At, item.At, item.Kind, item.Target = at.UnixMicro(), at.UnixMicro(), key.Kind, key.ID
			if key.Kind == "turn" {
				var value turn
				if err := s.openJSON(binding(owner, key.ID, key.Revision), sealed, &value); err != nil {
					return err
				}
				value.Revision = key.Revision
				value.SuggestionsDismissed = dismissed
				if !dismissed && len(value.Suggestions) == 0 && key.ID == out.Conversation && key.Revision == out.Revision && len(pendingSuggestions) >= 2 {
					value.Suggestions = pendingSuggestions
				}
				item.Turn = &value
			} else if key.Kind == "workflow" {
				item.Title = workflowLabel(item.Title)
				if sealed != nil {
					task, err := s.workflowOpen(workflowRef{owner, key.ID}, sealed)
					if err != nil {
						return err
					}
					if title := task.title(); title != "" {
						item.Title = title
					}
				}
			} else if key.Kind == "followup" {
				entry, err := s.agentEventOpen(owner, key.ID, sealed)
				if err != nil {
					return err
				}
				entry.Selected, _ = strconv.Atoi(item.State)
				item.Followup = &entry
				item.State = ""
			}
			keys = append(keys, key)
			out.Items = append(out.Items, item)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if !newer {
			for l, r := 0, len(out.Items)-1; l < r; l, r = l+1, r-1 {
				out.Items[l], out.Items[r] = out.Items[r], out.Items[l]
				keys[l], keys[r] = keys[r], keys[l]
			}
		}
		if len(keys) > 0 {
			out.Before, out.After = keys[0].encode(), keys[len(keys)-1].encode()
		}
		return nil
	})
	return out, err
}

const (
	greetingQuestion = "你好，我是 Personal Agent"
	greetingAnswer   = "我可以帮你处理邮件、日程、提醒和资料整理。\n\n在下方输入你想做的事，或点「+」连接 Google 账号开始。"
)

// ensureGreetingTx seeds a first-run greeting for accounts with no timeline
// content at all, so a new user lands on a real agent message instead of an
// empty screen. It runs inside the caller's scoped transaction: the greeting
// only persists when the surrounding timeline read succeeds.
func (s *store) ensureGreetingTx(ctx context.Context, tx pgx.Tx, owner int64) error {
	var fresh bool
	err := tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM webchat.turns WHERE owner_id=$1)
		AND NOT EXISTS(SELECT 1 FROM webchat.workflows WHERE owner_id=$1)
		AND NOT EXISTS(SELECT 1 FROM webchat.actions WHERE owner_id=$1)
		AND NOT EXISTS(SELECT 1 FROM webchat.agent_events WHERE owner_id=$1)
		AND NOT EXISTS(SELECT 1 FROM webchat.conversations WHERE owner_id=$1 AND id=$2)`,
		owner, timelineConversation(owner)).Scan(&fresh)
	if err != nil || !fresh {
		return err
	}
	return s.appendTurnTx(ctx, tx, owner, timelineConversation(owner), turn{
		Revision: 1, Automatic: true,
		Question: greetingQuestion,
		Answer:   greetingAnswer,
	})
}

func (s *server) timelineAPI(ctx context.Context, st *store, owner int64, r *http.Request) (any, error) {
	var err error
	if r.Method == http.MethodPost {
		var q struct {
			Revision int64 `json:"revision"`
		}
		if !decodeBody(r, &q) {
			return nil, errInvalid
		}
		if q.Revision <= 0 {
			return nil, errInvalid
		}
		err := st.dismissSuggestions(ctx, owner, q.Revision)
		return struct{}{}, err
	}
	q := r.URL.Query()
	if q.Get("include") == "work" {
		if len(q) != 1 {
			return nil, errInvalid
		}
		return st.recentWork(ctx, owner)
	}
	before, after, anchor := q.Get("before"), q.Get("after"), q.Get("anchor")
	if q.Has("q") {
		term := strings.TrimSpace(q.Get("q"))
		if term == "" || len(term) > searchQueryLimit || after != "" || anchor != "" || q.Has("revision") {
			return nil, errInvalid
		}
		var cursor *timelineCursor
		if before != "" {
			c, err := decodeTimelineCursor(before)
			if err != nil || c.Kind != "turn" || c.Revision <= 0 {
				return nil, errInvalid
			}
			cursor = &c
		}
		return st.searchTimeline(ctx, owner, term, cursor)
	}
	if before != "" && after != "" || anchor != "" && (!validID.MatchString(anchor) || before != "" || after != "") {
		return nil, errInvalid
	}
	var revision int64
	if raw := q.Get("revision"); raw != "" {
		revision, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || revision <= 0 || anchor == "" {
			return nil, errInvalid
		}
	}
	var cursor *timelineCursor
	for _, raw := range []string{before, after} {
		if raw != "" {
			c, err := decodeTimelineCursor(raw)
			if err != nil {
				return nil, errInvalid
			}
			cursor = &c
		}
	}
	return st.timeline(ctx, owner, cursor, after != "", anchor, revision, q.Get("include") == "followups")
}
