package webchat

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/endpoints"
	calendar "google.golang.org/api/calendar/v3"
	gmail "google.golang.org/api/gmail/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

const googleCallbackPath = "/auth/google/connectors/callback"

var errGoogleLogin = errors.New("Google authorization expired")

type refreshKey struct {
	owner   int64
	account string
}

type googlePlugin struct {
	db           grantStore
	config       oauth2.Config
	client       *http.Client
	key          []byte
	mu           sync.Mutex
	flows        map[string]googleFlow
	previews     map[string]mailPreview
	active       map[int64]bool
	watches      map[mailWatch]bool
	refreshMu    sync.Mutex
	refreshLocks map[refreshKey]*sync.Mutex
}
type googleFlow struct {
	owner                                       int64
	session, kind, mode, verifier, code, ticket string
	expires                                     time.Time
}
type connectorRequest struct {
	Kind    string `json:"kind"`
	Start   string `json:"start"`
	End     string `json:"end"`
	Mode    string `json:"mode"`
	Flow    string `json:"flow"`
	Ticket  string `json:"ticket"`
	Account string `json:"account"`
	ID      string `json:"id"`
	Query   string `json:"query"`
	Cursor  string `json:"cursor"`
	Page    string `json:"page"`
	Action  string `json:"action"`
	To      string `json:"to"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
	Revoke  bool   `json:"revoke"`
}

func newGooglePlugin(c Config, db grantStore) *googlePlugin {
	return &googlePlugin{
		db: db, key: c.Key, client: client(25 * time.Second),
		config: oauth2.Config{ClientID: c.GoogleClientID, ClientSecret: c.GoogleSecret, RedirectURL: c.Origin + googleCallbackPath, Endpoint: endpoints.Google},
		flows:  make(map[string]googleFlow), previews: make(map[string]mailPreview), active: make(map[int64]bool),
		watches: make(map[mailWatch]bool),
	}
}

func (s *server) connectorAPI(w http.ResponseWriter, r *http.Request, owner int64) {
	if r.Header.Get("X-Webchat-Session") == "" {
		reply(w, http.StatusUnauthorized, nil)
		return
	}
	g := s.googleApps
	if g == nil {
		reply(w, 501, nil)
		return
	}
	op := r.PathValue("op")
	var input connectorRequest
	if r.Method == "POST" {
		r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
		if !decodeBody(r, &input) {
			reply(w, 400, nil)
			return
		}
	}
	release, ok := g.reserveConnector(owner, op, input.Account)
	if !ok {
		reply(w, 429, nil)
		return
	}
	defer release()
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, oauth2.HTTPClient, g.client)
	var out any
	var err error
	if op == "alerts" {
		out, err = s.watchMail(ctx, r, owner, input)
	} else {
		out, err = s.connectorOperation(ctx, owner, sessionTag(r), op, input)
	}
	code := status(err)
	var api *googleapi.Error
	switch {
	case errors.Is(err, errGoogleLogin):
		code = 428
	case errors.As(err, &api):
		switch api.Code {
		case 401:
			code = 428
		case 400, 403, 404, 409, 429:
			code = api.Code
		default:
			code = 502
		}
	}
	reply(w, code, out)
}

func (s *server) connectorOperation(ctx context.Context, owner int64, session, op string, in connectorRequest) (any, error) {
	g := s.googleApps
	switch op {
	case "":
		records, err := g.db.connectionList(ctx, owner, "")
		if err != nil {
			return nil, err
		}
		accounts := []linkedAccount{}
		for _, rec := range records {
			accounts = append(accounts, rec.Account)
		}
		return accounts, nil
	case "connect":
		return g.connect(owner, session, in.Kind, in.Mode)
	case "finish":
		return g.finish(ctx, owner, session, in)
	}
	if !validID.MatchString(in.Account) {
		return nil, errInvalid
	}
	rows, err := g.db.connectionList(ctx, owner, in.Account)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, errMissing
	}
	rec := rows[0]
	if op == "digest" {
		if rec.Account.Kind != "gmail" {
			return nil, errDenied
		}
		if in.Action == "on" && rec.ClientID != g.config.ClientID {
			return nil, errGoogleLogin
		}
		return s.store.digestSetting(ctx, owner, rec, in.Action)
	}
	if op == "disconnect" {
		if err := g.db.deleteConnection(ctx, owner, rec); err != nil {
			return nil, err
		}
		revoked := false
		if in.Revoke && rec.ClientID == g.config.ClientID {
			form := url.Values{"token": {rec.Token.RefreshToken}}
			req, _ := http.NewRequestWithContext(ctx, "POST", "https://oauth2.googleapis.com/revoke", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if resp, e := g.client.Do(req); e == nil {
				revoked = resp.StatusCode == 200
				resp.Body.Close()
			}
		}
		return map[string]bool{"revoked": revoked}, nil
	}
	switch op {
	case "list", "get", "events", "alerts":
	case "modify", "prepare", "send", "createEvent":
		if rec.Account.Mode != "manage" {
			return nil, errDenied
		}
	default:
		return nil, errMissing
	}
	if (op == "events" || op == "createEvent") != (rec.Account.Kind == "calendar") {
		return nil, errDenied
	}
	rec, err = g.refresh(ctx, owner, rec)
	if err != nil {
		return nil, err
	}
	c := g.authorized(rec.Token)
	if rec.Account.Kind == "calendar" {
		api, e := calendar.NewService(ctx, option.WithHTTPClient(c))
		if e != nil {
			return nil, e
		}
		return calendarOperation(ctx, api, op, in)
	}
	service, e := gmail.NewService(ctx, option.WithHTTPClient(c))
	if e != nil {
		return nil, e
	}
	box := mailbox{service, rec, owner, session, nil}
	if st, ok := s.store.(*store); ok {
		if rules, e := st.mailRules(ctx, owner); e == nil {
			box.rules = rules
		}
	}
	switch op {
	case "alerts":
		batch, err := box.alerts(ctx, in.Cursor)
		if err != nil || len(batch.IDs) == 0 {
			return batch, err
		}
		// A grant can be removed or replaced while fetching message metadata.
		current, err := g.db.connectionList(ctx, owner, in.Account)
		if err != nil {
			return nil, err
		}
		if len(current) != 1 || current[0].Epoch != rec.Epoch {
			return nil, errMissing
		}
		return batch, nil
	case "list":
		return box.list(ctx, in)
	case "get":
		return box.get(ctx, in.ID, true)
	case "modify":
		return box.modify(ctx, in.ID, in.Action)
	case "prepare":
		return g.prepare(ctx, box, in)
	case "send":
		return g.send(ctx, box, in.Ticket)
	}
	return nil, errInvalid
}

func (g *googlePlugin) accountRefreshLock(owner int64, account string) *sync.Mutex {
	g.refreshMu.Lock()
	defer g.refreshMu.Unlock()
	if g.refreshLocks == nil {
		g.refreshLocks = make(map[refreshKey]*sync.Mutex)
	}
	k := refreshKey{owner: owner, account: account}
	lock := g.refreshLocks[k]
	if lock == nil {
		lock = &sync.Mutex{}
		g.refreshLocks[k] = lock
	}
	return lock
}

func (g *googlePlugin) refresh(ctx context.Context, owner int64, rec grantRecord) (grantRecord, error) {
	if rec.ClientID != g.config.ClientID {
		return rec, errGoogleLogin
	}
	if rec.Token.Valid() {
		return rec, nil
	}
	lock := g.accountRefreshLock(owner, rec.Account.ID)
	lock.Lock()
	defer lock.Unlock()

	// Re-read under the per-account lock: a concurrent read-only Google tool
	// on the same account may have already refreshed and persisted the token.
	if latest, err := g.db.connectionList(ctx, owner, rec.Account.ID); err == nil {
		if len(latest) != 1 || latest[0].Epoch != rec.Epoch {
			return rec, errMissing
		}
		rec = latest[0]
		if rec.ClientID != g.config.ClientID {
			return rec, errGoogleLogin
		}
		if rec.Token.Valid() {
			return rec, nil
		}
	}

	tok, e := g.config.TokenSource(ctx, rec.Token).Token()
	if e != nil {
		var retrieve *oauth2.RetrieveError
		if errors.As(e, &retrieve) && retrieve.ErrorCode == "invalid_grant" {
			return rec, errGoogleLogin
		}
		return rec, errModel
	}
	rec.Token = tok
	if e = g.db.saveConnection(ctx, owner, rec); e != nil {
		// Cross-process CAS race: if another instance already saved a valid
		// token for the exact same grant epoch, reuse it cleanly.
		if errors.Is(e, errConflict) {
			if latest, listErr := g.db.connectionList(ctx, owner, rec.Account.ID); listErr == nil &&
				len(latest) == 1 && latest[0].Epoch == rec.Epoch && latest[0].ClientID == g.config.ClientID && latest[0].Token.Valid() {
				return latest[0], nil
			}
		}
		return rec, e
	}
	return rec, nil
}

func (g *googlePlugin) authorized(t *oauth2.Token) *http.Client {
	c := *g.client
	c.Transport = &oauth2.Transport{Source: oauth2.StaticTokenSource(t), Base: g.client.Transport}
	return &c
}

func connectorScope(kind, mode string) string {
	if kind == "calendar" {
		if mode == "read" {
			return calendar.CalendarEventsOwnedReadonlyScope
		}
		if mode == "manage" {
			return calendar.CalendarEventsOwnedScope
		}
		return ""
	}
	if kind != "gmail" {
		return ""
	}
	if mode == "read" {
		return gmail.GmailReadonlyScope
	}
	if mode == "manage" {
		return gmail.GmailModifyScope
	}
	return ""
}

func (g *googlePlugin) connect(owner int64, session, kind, mode string) (any, error) {
	scope := connectorScope(kind, mode)
	if scope == "" {
		return nil, errInvalid
	}
	flow := googleFlow{owner: owner, session: session, kind: kind, mode: mode, verifier: oauth2.GenerateVerifier(), expires: time.Now().Add(10 * time.Minute)}
	state := opaque()
	g.mu.Lock()
	defer g.mu.Unlock()
	for k, v := range g.flows {
		if v.session == session {
			delete(g.flows, k)
		}
	}
	if len(g.flows) >= 2048 {
		return nil, errBusy
	}
	g.flows[state] = flow
	time.AfterFunc(10*time.Minute, func() { g.mu.Lock(); delete(g.flows, state); g.mu.Unlock() })
	cfg := g.config
	cfg.Scopes = []string{scope, "https://www.googleapis.com/auth/userinfo.email"}
	auth := cfg.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.S256ChallengeOption(flow.verifier), oauth2.SetAuthURLParam("prompt", "select_account consent"))
	return map[string]string{"url": auth, "flow": state}, nil
}

// The system browser has no Webchat cookie. A redirect never connects an
// inbox by itself. Only the originating signed-in session can finish.
func (s *server) googleCallback(w http.ResponseWriter, r *http.Request) {
	g := s.googleApps
	if g == nil {
		reply(w, 501, nil)
		return
	}
	query := r.URL.Query()
	state, code := query.Get("state"), query.Get("code")
	g.mu.Lock()
	defer g.mu.Unlock()
	f, ok := g.flows[state]
	if !ok || time.Now().After(f.expires) || f.ticket != "" {
		reply(w, 403, nil)
		return
	}
	target := "personalagent-connectors://oauth/complete"
	if query.Get("error") != "" || code == "" || len(code) > 4096 {
		delete(g.flows, state)
		target += "?cancelled=1"
	} else {
		f.ticket = opaque()
		f.code = code
		g.flows[state] = f
		target += "?ticket=" + url.QueryEscape(f.ticket)
	}
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusSeeOther)
}

func (g *googlePlugin) finish(ctx context.Context, owner int64, session string, in connectorRequest) (any, error) {
	g.mu.Lock()
	f, ok := g.flows[in.Flow]
	if !ok || f.owner != owner || f.session != session || f.ticket == "" || f.ticket != in.Ticket || time.Now().After(f.expires) {
		g.mu.Unlock()
		return nil, errDenied
	}
	delete(g.flows, in.Flow)
	g.mu.Unlock()
	tok, err := g.config.Exchange(ctx, f.code, oauth2.VerifierOption(f.verifier))
	if err != nil || tok.RefreshToken == "" || !tok.Valid() {
		return nil, errGoogleLogin
	}
	granted, _ := tok.Extra("scope").(string)
	if !slices.Contains(strings.Fields(granted), connectorScope(f.kind, f.mode)) {
		return nil, errDenied
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://www.googleapis.com/oauth2/v2/userinfo", nil)
	resp, e := g.authorized(tok).Do(req)
	if e != nil {
		return nil, errGoogleLogin
	}
	defer resp.Body.Close()
	var profile struct {
		Email    string `json:"email"`
		Verified bool   `json:"verified_email"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&profile) != nil || !profile.Verified {
		return nil, errGoogleLogin
	}
	addr := strings.ToLower(profile.Email)
	if parsed, e := mail.ParseAddress(addr); e != nil || parsed.Address != addr {
		return nil, errDenied
	}
	mac := hmac.New(sha256.New, g.key)
	fmt.Fprintf(mac, "google/account/v1/%d/%s/%s", owner, f.kind, addr)
	account := linkedAccount{f.kind, hex.EncodeToString(mac.Sum(nil)[:16]), addr, f.mode}
	all, e := g.db.connectionList(ctx, owner, "")
	if e != nil {
		return nil, e
	}
	if len(all) >= 24 && !slices.ContainsFunc(all, func(r grantRecord) bool { return r.Account.ID == account.ID }) {
		return nil, errBusy
	}
	rec := grantRecord{Account: account, ClientID: g.config.ClientID, Token: tok, Epoch: opaque()}
	if e = g.db.saveConnection(ctx, owner, rec); e != nil {
		return nil, e
	}
	return account, nil
}
