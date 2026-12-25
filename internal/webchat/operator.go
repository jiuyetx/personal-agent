package webchat

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
)

// A page can detect a cookie change in another tab without access to the
// HttpOnly cookie or GitHub identity. The tag is never a login credential.
func sessionTag(r *http.Request) string {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte("webchat-page/" + c.Value))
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

func (s *server) allowOperator(w http.ResponseWriter, r *http.Request) bool {
	owner, err := s.authorize(r)
	if err != nil {
		reply(w, status(err), nil)
		return false
	}
	if s.operatorID <= 0 || owner != s.operatorID {
		reply(w, 403, nil)
		return false
	}
	return true
}

func (s *server) traces(w http.ResponseWriter, r *http.Request) {
	if !s.allowOperator(w, r) {
		return
	}
	id := r.URL.Query().Get("id")
	if id != "" && !validID.MatchString(id) {
		reply(w, 400, nil)
		return
	}
	rows, err := recent(s.journal.dir, id)
	if rows == nil {
		rows = []trace{}
	}
	reply(w, status(err), rows)
}
