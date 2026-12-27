package webchat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"time"
)

// A page can detect a cookie change in another tab without access to the
// HttpOnly cookie or GitHub identity. The tag is never a login credential.
func sessionTag(r *http.Request) string {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return ""
	}
	return sessionTagForToken(c.Value)
}

func sessionTagForToken(token string) string {
	sum := sha256.Sum256([]byte("webchat-page/" + token))
	return hex.EncodeToString(sum[:16])
}

func (s *server) sessionInfo(w http.ResponseWriter, r *http.Request) {
	owner, err := s.authorize(r)
	if err != nil {
		reply(w, status(err), nil)
		return
	}
	reply(w, 200, map[string]any{"session_id": sessionTag(r), "operator": s.operatorID > 0 && owner == s.operatorID})
}

func (s *server) traces(w http.ResponseWriter, r *http.Request) {
	owner, err := s.authorize(r)
	if err != nil {
		reply(w, status(err), nil)
		return
	}
	if s.operatorID <= 0 || owner != s.operatorID {
		reply(w, 403, nil)
		return
	}
	id := r.URL.Query().Get("id")
	if id != "" && !validID.MatchString(id) {
		reply(w, 400, nil)
		return
	}
	var filter int64
	if raw := r.URL.Query().Get("owner"); raw != "" {
		filter, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || filter <= 0 {
			reply(w, 400, nil)
			return
		}
	}
	rows, err := recent(s.journal.dir, id)
	if err == nil && filter > 0 {
		kept := rows[:0]
		for _, row := range rows {
			if row.Owner == filter {
				kept = append(kept, row)
			}
		}
		rows = kept
	}
	if rows == nil {
		rows = []trace{}
	}
	reply(w, status(err), rows)
}

type traceOwner struct {
	ID     int64  `json:"id"`
	Login  string `json:"login,omitempty"`
	Traces int    `json:"traces"`
}

// traceOwners lists the accounts seen in recent traces so the operator view
// can attribute cost and latency per user. Logins resolve through the public
// GitHub profile API and are cached; failures degrade to the numeric ID.
func (s *server) traceOwners(w http.ResponseWriter, r *http.Request) {
	owner, err := s.authorize(r)
	if err != nil {
		reply(w, status(err), nil)
		return
	}
	if s.operatorID <= 0 || owner != s.operatorID {
		reply(w, 403, nil)
		return
	}
	rows, err := recent(s.journal.dir, "")
	if err != nil {
		reply(w, status(err), nil)
		return
	}
	counts := map[int64]int{}
	var ids []int64
	for _, row := range rows {
		if row.Owner <= 0 {
			continue
		}
		if counts[row.Owner] == 0 {
			ids = append(ids, row.Owner)
		}
		counts[row.Owner]++
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := make([]traceOwner, 0, len(ids))
	for _, id := range ids {
		out = append(out, traceOwner{ID: id, Login: s.loginFor(r.Context(), id), Traces: counts[id]})
	}
	reply(w, 200, out)
}

// loginFor resolves a GitHub login for an account ID seen in traces. Results
// (including misses) are cached for the process lifetime; the lookup is a
// public profile read and never blocks the trace list on failure.
func (s *server) loginFor(ctx context.Context, id int64) string {
	// Social identities are internal. Never query GitHub with their IDs.
	if id >= socialOwnerBase {
		return ""
	}
	s.mu.Lock()
	if login, ok := s.logins[id]; ok {
		s.mu.Unlock()
		return login
	}
	s.mu.Unlock()
	login := ""
	req, err := http.NewRequestWithContext(ctx, "GET", "https://api.github.com/user/"+strconv.FormatInt(id, 10), nil)
	if err == nil {
		if resp, err := client(5 * time.Second).Do(req); err == nil {
			defer resp.Body.Close()
			var profile struct {
				Login string `json:"login"`
			}
			if resp.StatusCode == 200 && json.NewDecoder(resp.Body).Decode(&profile) == nil {
				login = profile.Login
			}
		}
	}
	s.mu.Lock()
	if s.logins == nil {
		s.logins = map[int64]string{}
	}
	s.logins[id] = login
	s.mu.Unlock()
	return login
}
