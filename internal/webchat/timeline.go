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

const timelineRows = `
	SELECT timeline_at AS at, conversation_id AS id, revision, 'turn' AS kind, payload,
		legacy_time, suggestions_dismissed AS dismissed, '' AS title, '' AS state
	FROM webchat.turns WHERE owner_id=$1
	UNION ALL
	SELECT coalesce(finished_at,created_at),id,0,'workflow',CASE WHEN kind='personal_task' THEN payload END,false,false,kind,status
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
		rowsSQL += timelineFollowups
	}
	out := timelinePage{Items: []timelineItem{}, Conversation: timelineConversation(owner)}
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, "SELECT revision FROM webchat.conversations WHERE owner_id=$1 AND id=$2",
			owner, out.Conversation).Scan(&out.Revision)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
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
				plain, err := s.aead.Open(nil, nil, sealed, binding(owner, key.ID, key.Revision))
				if err != nil {
					return err
				}
				var value turn
				if err := json.Unmarshal(plain, &value); err != nil {
					return err
				}
				value.Revision = key.Revision
				value.SuggestionsDismissed = dismissed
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

func (s *server) timelineAPI(w http.ResponseWriter, r *http.Request) {
	owner, err := s.authorize(r)
	if err != nil {
		reply(w, status(err), nil)
		return
	}
	st, ok := s.store.(*store)
	if !ok {
		reply(w, 503, nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	if r.Method == http.MethodPost {
		var q struct {
			Revision int64 `json:"revision"`
		}
		if !readV2Body(w, r, &q) {
			return
		}
		if q.Revision <= 0 {
			reply(w, 400, nil)
			return
		}
		err := st.dismissSuggestions(ctx, owner, q.Revision)
		reply(w, status(err), struct{}{})
		return
	}
	q := r.URL.Query()
	before, after, anchor := q.Get("before"), q.Get("after"), q.Get("anchor")
	if q.Has("q") {
		term := strings.TrimSpace(q.Get("q"))
		if term == "" || len(term) > searchQueryLimit || after != "" || anchor != "" || q.Has("revision") {
			reply(w, 400, nil)
			return
		}
		var cursor *timelineCursor
		if before != "" {
			c, err := decodeTimelineCursor(before)
			if err != nil || c.Kind != "turn" || c.Revision <= 0 {
				reply(w, 400, nil)
				return
			}
			cursor = &c
		}
		result, err := st.searchTimeline(ctx, owner, term, cursor)
		reply(w, status(err), result)
		return
	}
	if before != "" && after != "" || anchor != "" && (!validID.MatchString(anchor) || before != "" || after != "") {
		reply(w, 400, nil)
		return
	}
	var revision int64
	if raw := q.Get("revision"); raw != "" {
		revision, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || revision <= 0 || anchor == "" {
			reply(w, 400, nil)
			return
		}
	}
	var cursor *timelineCursor
	for _, raw := range []string{before, after} {
		if raw != "" {
			c, err := decodeTimelineCursor(raw)
			if err != nil {
				reply(w, 400, nil)
				return
			}
			cursor = &c
		}
	}
	data, err := st.timeline(ctx, owner, cursor, after != "", anchor, revision, q.Get("include") == "followups")
	reply(w, status(err), data)
}
