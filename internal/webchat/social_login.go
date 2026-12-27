package webchat

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	googleLoginCallback = "/auth/google/login/callback"
	appleLoginCallback  = "/auth/apple/login/callback"
	loginReturn         = "personalagent-login://oauth/complete?"
)

type socialStore interface {
	socialOwner(context.Context, string, string) (int64, error)
}

type loginProvider struct {
	config   oauth2.Config
	verifier *oidc.IDTokenVerifier
}

type loginFlow struct {
	provider, challenge, nonce, pkce string
	ticket, code                     string
	expires                          time.Time
}

type socialLogin struct {
	db        socialStore
	client    *http.Client
	providers map[string]loginProvider
	slots     chan struct{}

	mu     sync.Mutex
	flows  map[string]loginFlow
	window time.Time
	starts int
}

func newSocialLogin(c Config, db socialStore, httpClient *http.Client) *socialLogin {
	l := &socialLogin{db: db, client: httpClient, providers: make(map[string]loginProvider),
		flows: make(map[string]loginFlow), slots: make(chan struct{}, 32)}
	// Public signing keys are cached per issuer. Never fetch endpoints named by
	// a token or by the caller. Missing credentials disable only that provider.
	add := func(provider, id, secret, callback, issuer, authorize, token, keys string) {
		if id == "" || secret == "" {
			return
		}
		cfg := oauth2.Config{ClientID: id, ClientSecret: secret, RedirectURL: c.Origin + callback,
			Scopes:   []string{oidc.ScopeOpenID},
			Endpoint: oauth2.Endpoint{AuthURL: authorize, TokenURL: token, AuthStyle: oauth2.AuthStyleInParams}}
		jwks := oidc.NewRemoteKeySet(oidc.ClientContext(context.Background(), httpClient), keys)
		l.providers[provider] = loginProvider{cfg, oidc.NewVerifier(issuer, jwks, &oidc.Config{
			ClientID: id, SupportedSigningAlgs: []string{oidc.RS256},
		})}
	}
	add("google", c.GoogleLoginID, c.GoogleLoginSecret, googleLoginCallback, "https://accounts.google.com",
		"https://accounts.google.com/o/oauth2/v2/auth", "https://oauth2.googleapis.com/token", "https://www.googleapis.com/oauth2/v3/certs")
	add("apple", c.AppleLoginID, c.AppleLoginSecret, appleLoginCallback, "https://appleid.apple.com",
		"https://appleid.apple.com/auth/authorize", "https://appleid.apple.com/auth/token", "https://appleid.apple.com/auth/keys")
	return l
}

func (s *server) loginRequest(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.Header.Get("Origin") != s.auth.origin {
		reply(w, 403, nil)
		return false
	}
	if s.social == nil {
		reply(w, 501, nil)
		return false
	}
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	dec.DisallowUnknownFields()
	if media != "application/json" || dec.Decode(dst) != nil || dec.Decode(new(any)) != io.EOF {
		reply(w, 400, nil)
		return false
	}
	return true
}

func loginToken(v string) bool {
	if len(v) != 43 {
		return false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(v)
	return err == nil && len(b) == 32
}

func (l *socialLogin) reserve(state string, flow loginFlow) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if now.Sub(l.window) >= time.Minute {
		l.starts = 0
		l.window = now
	}
	if l.starts >= 300 || len(l.flows) >= 2048 {
		return false
	}
	l.starts++
	l.flows[state] = flow
	time.AfterFunc(time.Until(flow.expires), func() {
		l.mu.Lock()
		delete(l.flows, state)
		l.mu.Unlock()
	})
	return true
}

func (s *server) loginStart(w http.ResponseWriter, r *http.Request) {
	var in struct{ Provider, Challenge string }
	if !s.loginRequest(w, r, &in) {
		return
	}
	if (in.Provider != "google" && in.Provider != "apple") || !loginToken(in.Challenge) {
		reply(w, 400, nil)
		return
	}
	p, ok := s.social.providers[in.Provider]
	if !ok {
		reply(w, 501, nil)
		return
	}
	state := opaque()
	f := loginFlow{provider: in.Provider, challenge: in.Challenge, nonce: opaque(), expires: time.Now().Add(10 * time.Minute)}
	options := []oauth2.AuthCodeOption{oidc.Nonce(f.nonce)}
	if in.Provider == "google" {
		// This verifier protects the provider hop. The app proof protects the
		// separate handoff from the user's system browser back to the app.
		f.pkce = oauth2.GenerateVerifier()
		options = append(options, oauth2.S256ChallengeOption(f.pkce))
	} else {
		options = append(options, oauth2.SetAuthURLParam("response_mode", "form_post"))
	}
	if !s.social.reserve(state, f) {
		reply(w, 429, nil)
		return
	}
	reply(w, 200, map[string]string{"state": state, "url": p.config.AuthCodeURL(state, options...)})
}

// Only the browser sees the provider callback. No account, session or provider
// token is returned through the app's custom URL scheme.
func (s *server) loginCallback(w http.ResponseWriter, r *http.Request) {
	l := s.social
	provider := "google"
	if r.URL.Path == appleLoginCallback {
		provider = "apple"
	}
	if l == nil || l.providers[provider].verifier == nil {
		reply(w, 501, nil)
		return
	}
	var q url.Values
	if provider == "apple" {
		media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if media != "application/x-www-form-urlencoded" || r.URL.RawQuery != "" || r.ParseForm() != nil {
			reply(w, 400, nil)
			return
		}
		q = r.PostForm
	} else {
		if r.Method != http.MethodGet || len(r.URL.RawQuery) > 16<<10 {
			reply(w, 400, nil)
			return
		}
		q = r.URL.Query()
	}
	state, code := q.Get("state"), q.Get("code")
	if len(q["state"]) != 1 || !loginToken(state) || len(q["code"]) > 1 || len(code) > 4096 {
		reply(w, 400, nil)
		return
	}
	l.mu.Lock()
	f, ok := l.flows[state]
	if !ok || f.provider != provider || f.ticket != "" || !time.Now().Before(f.expires) {
		l.mu.Unlock()
		reply(w, 401, nil)
		return
	}
	out := url.Values{"state": {state}}
	if q.Has("error") || code == "" {
		delete(l.flows, state)
		// Only an explicit cancellation should silently dismiss the chooser.
		// Never forward a provider's raw error text to the custom URL scheme.
		switch q.Get("error") {
		case "access_denied", "user_cancelled_authorize":
			out.Set("cancelled", "1")
		default:
			out.Set("failed", "1")
		}
	} else {
		f.code, f.ticket = code, opaque()
		f.expires = minTime(f.expires, time.Now().Add(2*time.Minute))
		l.flows[state] = f
		out.Set("ticket", f.ticket)
	}
	l.mu.Unlock()
	w.Header().Set("Location", loginReturn+out.Encode())
	w.WriteHeader(http.StatusSeeOther)
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (l *socialLogin) consume(state, ticket, verifier string) (loginFlow, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, ok := l.flows[state]
	if !ok || !time.Now().Before(f.expires) || f.ticket == "" ||
		subtle.ConstantTimeCompare([]byte(f.ticket), []byte(ticket)) != 1 ||
		subtle.ConstantTimeCompare([]byte(f.challenge), []byte(oauth2.S256ChallengeFromVerifier(verifier))) != 1 {
		return loginFlow{}, false
	}
	delete(l.flows, state)
	return f, true
}

func (l *socialLogin) identify(ctx context.Context, f loginFlow) (int64, error) {
	p := l.providers[f.provider]
	var opts []oauth2.AuthCodeOption
	if f.pkce != "" {
		opts = append(opts, oauth2.VerifierOption(f.pkce))
	}
	tokens, err := p.config.Exchange(oidc.ClientContext(ctx, l.client), f.code, opts...)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, errModel
	}
	raw, _ := tokens.Extra("id_token").(string)
	id, err := p.verifier.Verify(ctx, raw)
	if err != nil || len(id.Audience) != 1 || id.Nonce != f.nonce || id.Nonce == "" ||
		id.Subject == "" || len(id.Subject) > 255 || id.IssuedAt.IsZero() ||
		id.IssuedAt.After(time.Now().Add(time.Minute)) || !id.Expiry.After(id.IssuedAt) {
		return 0, errUnauthenticated
	}
	var claims struct {
		Authorized string `json:"azp"`
	}
	if id.Claims(&claims) != nil || (claims.Authorized != "" && claims.Authorized != p.config.ClientID) {
		return 0, errUnauthenticated
	}
	for _, ch := range id.Subject {
		if ch < 0x21 || ch > 0x7e {
			return 0, errUnauthenticated
		}
	}
	return l.db.socialOwner(ctx, f.provider, id.Subject)
}

func (s *server) loginFinish(w http.ResponseWriter, r *http.Request) {
	var in struct{ State, Ticket, Verifier string }
	if !s.loginRequest(w, r, &in) {
		return
	}
	if !loginToken(in.State) || !loginToken(in.Ticket) || !loginToken(in.Verifier) {
		reply(w, 400, nil)
		return
	}
	l := s.social
	select {
	case l.slots <- struct{}{}:
		defer func() { <-l.slots }()
	default:
		reply(w, 429, nil)
		return
	}
	f, ok := l.consume(in.State, in.Ticket, in.Verifier)
	if !ok {
		reply(w, 401, nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	owner, err := l.identify(ctx, f)
	if err != nil {
		reply(w, status(err), nil)
		return
	}
	if owner < socialOwnerBase || owner == s.operatorID {
		reply(w, 503, nil)
		return
	}
	token := s.auth.issue(w, r, owner)
	if token == "" {
		reply(w, 503, nil)
		return
	}
	reply(w, 200, map[string]string{"session_id": sessionTagForToken(token)})
}
