package webchat

import (
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	sessionCookie = "__Host-pa_session"
	stateCookie   = "__Host-pa_login"
	lifetime      = 12 * time.Hour
	callback      = "/auth/github/callback"
)

type auth struct {
	origin, clientID, secret string
	client                   *http.Client
	sessionKey               []byte
	sessions                 sessionStore
}

func newAuth(c Config, sessions sessionStore) (*auth, error) {
	key, err := hkdf.Key(sha256.New, c.Key, nil, "webchat/session/v1/"+c.Origin, sha256.Size)
	if err != nil {
		return nil, err
	}
	return &auth{origin: c.Origin, clientID: c.ClientID, secret: c.ClientSecret,
		client: client(10 * time.Second), sessionKey: key, sessions: sessions}, nil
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

func (a *auth) digest(token string) string {
	mac := hmac.New(sha256.New, a.sessionKey)
	mac.Write([]byte(token))
	return hex.EncodeToString(mac.Sum(nil))
}

func (a *auth) requestDigest(r *http.Request) string {
	c, err := r.Cookie(sessionCookie)
	if err != nil || !loginToken(c.Value) {
		return ""
	}
	return a.digest(c.Value)
}

// Rotate the old session and commit the new one before sending its cookie.
func (a *auth) issue(w http.ResponseWriter, r *http.Request, owner int64) string {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	token := opaque()
	if err := a.sessions.replaceSession(ctx, a.requestDigest(r), a.digest(token), owner); err != nil {
		return ""
	}
	cookie(w, sessionCookie, token, lifetime)
	return token
}

func (a *auth) owner(r *http.Request) (int64, error) {
	digest := a.requestDigest(r)
	if digest == "" {
		return 0, errUnauthenticated
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	return a.sessions.sessionOwner(ctx, digest)
}
