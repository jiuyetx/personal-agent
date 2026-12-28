package webchat

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"personal-agent/internal/schedule"
)

// REST surface for the iOS task center and today view. The chat tools in
// schedule.go remain the natural-language path; these endpoints let the app
// list, create and control the same webchat.scheduled rows.

type apiSchedule struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Spec      string `json:"spec"`
	Text      string `json:"text"`
	Status    string `json:"status"`
	NextRunAt int64  `json:"next_run_at,omitempty"`
	LastRunAt int64  `json:"last_run_at,omitempty"`
	Runs      int    `json:"runs"`
	Conv      string `json:"conversation_id"`
}

func apiSched(x schedRow, text string) apiSchedule {
	out := apiSchedule{ID: x.ID, Kind: x.Kind, Spec: x.Spec, Text: text, Status: x.Status,
		Runs: x.Runs, Conv: x.Conv}
	if x.Status == "active" || x.Status == "paused" {
		out.NextRunAt = x.NextRunAt.Unix()
	}
	if !x.LastRunAt.IsZero() {
		out.LastRunAt = x.LastRunAt.Unix()
	}
	return out
}

// scheduledPayloads lists the owner's tasks newest-first and opens each
// sealed payload for its text. Bounded at 100 rows like scheduledList.
func (s *store) scheduledPayloads(ctx context.Context, owner int64) ([]apiSchedule, error) {
	var rows []schedRow
	var sealed [][]byte
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		q, err := tx.Query(ctx, "SELECT "+schedFields+",payload FROM webchat.scheduled WHERE owner_id=$1 ORDER BY created_at DESC LIMIT 100", owner)
		if err != nil {
			return err
		}
		defer q.Close()
		for q.Next() {
			var x schedRow
			var p []byte
			if err := scanSched(q, &x, &p); err != nil {
				return err
			}
			rows = append(rows, x)
			sealed = append(sealed, p)
		}
		return q.Err()
	})
	if err != nil {
		return nil, err
	}
	out := make([]apiSchedule, 0, len(rows))
	for i, x := range rows {
		var p schedPayload
		plain, err := s.aead.Open(nil, nil, sealed[i], schedBinding(owner, x.ID))
		if err == nil && json.Unmarshal(plain, &p) == nil {
			out = append(out, apiSched(x, p.Text))
			continue
		}
		out = append(out, apiSched(x, ""))
	}
	return out, nil
}

func decodeBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if media != "application/json" || dec.Decode(dst) != nil || dec.Decode(new(any)) != io.EOF {
		reply(w, 400, nil)
		return false
	}
	return true
}

type scheduleCreateBody struct {
	Kind           string `json:"kind"`
	When           string `json:"when"`
	Text           string `json:"text"`
	ConversationID string `json:"conversation_id"`
}

func (s *server) scheduled(w http.ResponseWriter, r *http.Request) {
	owner, err := s.authorize(r)
	if err != nil {
		reply(w, status(err), nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	st, ok := s.store.(*store)
	if !ok {
		reply(w, 503, nil)
		return
	}
	id := r.PathValue("id")
	switch {
	case r.Method == "GET" && id == "":
		data, err := st.scheduledPayloads(ctx, owner)
		reply(w, status(err), data)
	case r.Method == "POST" && id == "":
		var body scheduleCreateBody
		if !decodeBody(w, r, &body) {
			return
		}
		data, err := s.createSchedule(ctx, st, owner, body)
		reply(w, status(err), data)
	case r.Method == "POST" && id != "":
		var body struct {
			Action string `json:"action"`
		}
		if !decodeBody(w, r, &body) {
			return
		}
		if !validID.MatchString(id) {
			reply(w, 404, nil)
			return
		}
		if _, err := st.scheduledUpdate(ctx, owner, id, body.Action); err != nil {
			reply(w, status(err), nil)
			return
		}
		row, plain, err := st.scheduledGet(ctx, owner, id)
		if err != nil {
			reply(w, status(err), nil)
			return
		}
		var p schedPayload
		text := ""
		if json.Unmarshal(plain, &p) == nil {
			text = p.Text
		}
		reply(w, 200, apiSched(row, text))
	default:
		reply(w, 405, nil)
	}
}

func (s *server) createSchedule(ctx context.Context, st *store, owner int64, body scheduleCreateBody) (apiSchedule, error) {
	var out apiSchedule
	kind := strings.TrimSpace(body.Kind)
	if !schedule.ValidKind(kind) {
		return out, errInvalid
	}
	text := strings.TrimSpace(body.Text)
	if text == "" || utf8.RuneCountInString(text) > schedTextRunes {
		return out, errInvalid
	}
	conv := strings.TrimSpace(body.ConversationID)
	if conv == "" {
		conv = randomID()
	} else if !validID.MatchString(conv) {
		return out, errInvalid
	}
	sch, err := schedule.Parse(body.When, time.Now())
	if err != nil {
		return out, errInvalid
	}
	next, ok := sch.First(time.Now())
	if !ok {
		return out, errInvalid
	}
	id := randomID()
	sealed, err := st.scheduledSeal(owner, id, schedPayload{Text: text})
	if err != nil {
		return out, err
	}
	row, err := st.scheduledCreate(ctx, owner, id, kind, sch.String(), conv, sealed, next)
	if err != nil {
		return out, err
	}
	return apiSched(row, text), nil
}

// todayDigest describes one connected Gmail account's digest subscription for
// the iOS today view.
type todayDigest struct {
	Account string `json:"account"`
	Email   string `json:"email"`
	Enabled bool   `json:"enabled"`
	Cutoff  int64  `json:"cutoff,omitempty"`
	Latest  string `json:"latest,omitempty"`
	Problem string `json:"problem,omitempty"`
}

// today aggregates what the app can show without a model call: upcoming
// scheduled tasks and per-account digest state.
func (s *server) today(w http.ResponseWriter, r *http.Request) {
	owner, err := s.authorize(r)
	if err != nil {
		reply(w, status(err), nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	st, ok := s.store.(*store)
	if !ok {
		reply(w, 503, nil)
		return
	}
	digests := []todayDigest{}
	if s.googleApps != nil {
		grants, err := st.connectionList(ctx, owner, "")
		if err != nil {
			reply(w, status(err), nil)
			return
		}
		for _, g := range grants {
			if g.Account.Kind != "gmail" {
				continue
			}
			setting, err := st.digestSetting(ctx, owner, g, "status")
			if err != nil {
				reply(w, status(err), nil)
				return
			}
			digests = append(digests, todayDigest{Account: g.Account.ID, Email: g.Account.Email,
				Enabled: setting.Enabled, Cutoff: setting.Cutoff, Latest: setting.Latest, Problem: setting.Problem})
		}
	}
	tasks, err := st.scheduledPayloads(ctx, owner)
	if err != nil {
		reply(w, status(err), nil)
		return
	}
	soon := time.Now().Add(24 * time.Hour)
	upcoming := []apiSchedule{}
	for _, t := range tasks {
		if t.Status == "active" && t.NextRunAt > 0 && time.Unix(t.NextRunAt, 0).Before(soon) {
			upcoming = append(upcoming, t)
		}
	}
	sort.Slice(upcoming, func(i, j int) bool { return upcoming[i].NextRunAt < upcoming[j].NextRunAt })
	if len(upcoming) > 8 {
		upcoming = upcoming[:8]
	}
	reply(w, 200, map[string]any{
		"digests":   digests,
		"scheduled": upcoming,
		"tasks":     len(tasks),
	})
}
