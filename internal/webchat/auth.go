package webchat

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	sessionCookie = "__Host-pa_session"
	stateCookie   = "__Host-pa_login"
	lifetime      = 12 * time.Hour
	callback      = "/auth/github/callback"
)

type session struct {
	owner   int64
	expires time.Time
}

type auth struct {
	origin, clientID, secret string
	client                   *http.Client
	mu                       sync.Mutex
	sessions                 map[[32]byte]session
}

func opaque() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func cookie(w http.ResponseWriter, name, value string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: int(ttl / time.Second), HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
}

func (a *auth) login(w http.ResponseWriter, r *http.Request) {
	state, verifier := opaque(), opaque()
	value := state + "." + verifier
	if r.URL.Query().Get("next") == "trace" {
		value += ".trace"
	}
	cookie(w, stateCookie, value, 10*time.Minute)
	challenge := sha256.Sum256([]byte(verifier))
	params := url.Values{
		"client_id": {a.clientID}, "redirect_uri": {a.origin + callback}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"},
		"scope": {""},
	}
	http.Redirect(w, r, "https://github.com/login/oauth/authorize?"+params.Encode(), http.StatusFound)
}

func (a *auth) github(req *http.Request, v any) error {
	req.Header.Set("Accept", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("github rejected request")
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 128<<10)).Decode(v)
}

func (a *auth) exchange(r *http.Request, code, verifier string) (int64, error) {
	params := url.Values{"client_id": {a.clientID}, "client_secret": {a.secret}, "code": {code},
		"redirect_uri": {a.origin + callback}, "code_verifier": {verifier}}
	req, err := http.NewRequestWithContext(r.Context(), "POST", "https://github.com/login/oauth/access_token", strings.NewReader(params.Encode()))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var token struct {
		Access string `json:"access_token"`
	}
	if err := a.github(req, &token); err != nil || token.Access == "" {
		return 0, errors.New("github exchange failed")
	}
	req, err = http.NewRequestWithContext(r.Context(), "GET", "https://api.github.com/user", nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token.Access)
	var profile struct {
		ID int64 `json:"id"`
	}
	if err := a.github(req, &profile); err != nil || profile.ID <= 0 || profile.ID >= socialOwnerBase {
		return 0, errors.New("github identity failed")
	}
	return profile.ID, nil
}

func (a *auth) finish(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(stateCookie)
	cookie(w, stateCookie, "", -time.Second)
	if err != nil {
		w.WriteHeader(403)
		return
	}
	value, tracePage := strings.CutSuffix(c.Value, ".trace")
	state, verifier, ok := strings.Cut(value, ".")
	q := r.URL.Query()
	if !ok || len(state) != 43 || len(verifier) != 43 || subtle.ConstantTimeCompare([]byte(state), []byte(q.Get("state"))) != 1 || q.Get("code") == "" {
		w.WriteHeader(403)
		return
	}
	owner, err := a.exchange(r, q.Get("code"), verifier)
	if err != nil {
		w.WriteHeader(401)
		return
	}
	if a.issue(w, r, owner) == "" {
		w.WriteHeader(503)
		return
	}
	next := "/"
	if tracePage {
		next = "/trace"
	}
	http.Redirect(w, r, a.origin+next, http.StatusSeeOther)
}

// All providers use the same session lifecycle. Only the hash is retained.
func (a *auth) issue(w http.ResponseWriter, r *http.Request, owner int64) string {
	a.revoke(r)
	token := opaque()
	now := time.Now()
	a.mu.Lock()
	for k, s := range a.sessions {
		if !now.Before(s.expires) {
			delete(a.sessions, k)
		}
	}
	if len(a.sessions) >= 10000 {
		a.mu.Unlock()
		return ""
	}
	a.sessions[sha256.Sum256([]byte(token))] = session{owner, now.Add(lifetime)}
	a.mu.Unlock()
	cookie(w, sessionCookie, token, lifetime)
	return token
}

func (a *auth) revoke(r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		a.mu.Lock()
		delete(a.sessions, sha256.Sum256([]byte(c.Value)))
		a.mu.Unlock()
	}
}

func (a *auth) owner(r *http.Request) int64 {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.sessions[sha256.Sum256([]byte(c.Value))]
	if !time.Now().Before(s.expires) {
		return 0
	}
	return s.owner
}
