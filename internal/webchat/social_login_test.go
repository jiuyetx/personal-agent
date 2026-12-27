package webchat

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/oauth2"
)

type fakeSocialOwner func(string, string) (int64, error)

func (f fakeSocialOwner) socialOwner(_ context.Context, provider, subject string) (int64, error) {
	return f(provider, subject)
}

func loginJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func loginResponse(v any) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(loginJSON(v)))}
}

func loginTestKey(t *testing.T) (jose.Signer, jose.JSONWebKeySet) {
	t.Helper()
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: private}, new(jose.SignerOptions).WithHeader("kid", "test-key"))
	if err != nil {
		t.Fatal(err)
	}
	return signer, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &private.PublicKey, KeyID: "test-key", Algorithm: "RS256", Use: "sig"}}}
}

func loginTestStart(t *testing.T, h http.Handler, provider string) (url.Values, string) {
	t.Helper()
	verifier := opaque()
	payload := map[string]string{"provider": provider, "challenge": oauth2.S256ChallengeFromVerifier(verifier)}
	r := request(h, "POST", "/v1/auth/start", loginJSON(payload), "")
	var start struct{ URL, State string }
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &start) != nil || !loginToken(start.State) || len(r.Result().Cookies()) != 0 {
		t.Fatal("start", r.Code)
	}
	u, err := url.Parse(start.URL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	expect := "https://accounts.google.com/o/oauth2/v2/auth"
	if provider == "apple" {
		expect = "https://appleid.apple.com/auth/authorize"
	}
	if u.Scheme+"://"+u.Host+u.Path != expect || q.Get("redirect_uri") != testOrigin+"/auth/"+provider+"/login/callback" || q.Get("response_type") != "code" ||
		q.Get("state") != start.State || q.Get("scope") != "openid" || q.Has("prompt") || q.Has("client_secret") || !loginToken(q.Get("nonce")) || q.Get("nonce") == start.State || strings.Contains(start.URL, verifier) {
		t.Fatal("unexpected authorization URL")
	}
	if provider == "google" && (!loginToken(q.Get("code_challenge")) || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == payload["challenge"]) {
		t.Fatal("missing separate Google PKCE")
	}
	if provider == "apple" && (q.Get("response_mode") != "form_post" || q.Has("code_challenge")) {
		t.Fatal("incorrect Apple flow")
	}
	return q, verifier
}

func loginTestCallback(h http.Handler, provider string, q url.Values) *httptest.ResponseRecorder {
	if provider == "google" {
		return request(h, "GET", googleLoginCallback+"?"+q.Encode(), "", "")
	}
	r := httptest.NewRequest("POST", testOrigin+appleLoginCallback, strings.NewReader(q.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "https://appleid.apple.com")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestSocialLoginEndToEnd(t *testing.T) {
	signer, keys := loginTestKey(t)
	for _, provider := range []string{"apple", "google"} {
		t.Run(provider, func(t *testing.T) {
			s := testServer(t, nil, "")
			old := signIn(s, 123)
			cfg := Config{Origin: testOrigin, GoogleLoginID: "google-client", GoogleLoginSecret: "google-secret", AppleLoginID: "apple-client", AppleLoginSecret: "apple-secret"}
			var calls, users atomic.Int32
			var q url.Values
			db := fakeSocialOwner(func(p, sub string) (int64, error) {
				users.Add(1)
				if p != provider || sub != "stable-subject" {
					t.Error("wrong account key")
				}
				return socialOwnerBase + 7, nil
			})
			issuer, keysURI, tokenURI := "https://accounts.google.com", "https://www.googleapis.com/oauth2/v3/certs", "https://oauth2.googleapis.com/token"
			if provider == "apple" {
				issuer = "https://appleid.apple.com"
				keysURI = issuer + "/auth/keys"
				tokenURI = issuer + "/auth/token"
			}
			c := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
				switch r.URL.String() {
				case keysURI:
					if r.Method != "GET" || r.Header.Get("Authorization") != "" {
						t.Error("wrong key request")
					}
					return loginResponse(keys), nil
				case tokenURI:
					calls.Add(1)
					if r.Method != "POST" || r.FormValue("code") != "provider-code" || r.FormValue("redirect_uri") != q.Get("redirect_uri") ||
						r.FormValue("client_id") != provider+"-client" || r.FormValue("client_secret") != provider+"-secret" {
						t.Error("wrong code exchange")
					}
					if provider == "google" && oauth2.S256ChallengeFromVerifier(r.FormValue("code_verifier")) != q.Get("code_challenge") {
						t.Error("PKCE mismatch")
					}
					if provider == "apple" && r.FormValue("code_verifier") != "" {
						t.Error("unexpected Apple verifier")
					}
					claims := map[string]any{"iss": issuer, "sub": "stable-subject", "email": "unrelated@example.test", "aud": provider + "-client", "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(), "nonce": q.Get("nonce")}
					signed, err := jwt.Signed(signer).Claims(claims).Serialize()
					if err != nil {
						return nil, err
					}
					return loginResponse(map[string]string{"id_token": signed, "access_token": "provider-token", "token_type": "Bearer"}), nil
				default:
					return nil, fmt.Errorf("unexpected URL %s", r.URL.Path)
				}
			})}
			s.social = newSocialLogin(cfg, db, c)
			h := s.routes()
			var verifier string
			q, verifier = loginTestStart(t, h, provider)
			cb := url.Values{"state": {q.Get("state")}, "code": {"provider-code"}}
			other := map[string]string{"apple": "google", "google": "apple"}[provider]
			if loginTestCallback(h, other, cb).Code != 401 {
				t.Fatal("cross provider")
			}
			handoff := loginTestCallback(h, provider, cb)
			dest, err := url.Parse(handoff.Header().Get("Location"))
			if err != nil || handoff.Code != 303 || dest.Scheme != "personalagent-login" || dest.Host != "oauth" || dest.Path != "/complete" || len(dest.Query()) != 2 ||
				dest.Query().Get("state") != q.Get("state") || !loginToken(dest.Query().Get("ticket")) || len(handoff.Result().Cookies()) != 0 || calls.Load() != 0 || handoff.Body.Len() != 0 {
				t.Fatal("invalid handoff", handoff.Code)
			}
			if loginTestCallback(h, provider, cb).Code != 401 {
				t.Fatal("callback replay")
			}
			redeem := func(ticket, proof string) *httptest.ResponseRecorder {
				args := map[string]string{"state": q.Get("state"), "ticket": ticket, "verifier": proof}
				return request(h, "POST", "/v1/auth/finish", loginJSON(args), old)
			}
			ticket := dest.Query().Get("ticket")
			if redeem(ticket, opaque()).Code != 401 || redeem(opaque(), verifier).Code != 401 || calls.Load() != 0 {
				t.Fatal("failed mobile binding")
			}
			responses := make(chan *httptest.ResponseRecorder, 2)
			for range 2 {
				go func() { responses <- redeem(ticket, verifier) }()
			}
			ok, denied := <-responses, <-responses
			if ok.Code != 200 {
				ok, denied = denied, ok
			}
			if ok.Code != 200 || denied.Code != 401 || calls.Load() != 1 || users.Load() != 1 || len(denied.Result().Cookies()) != 0 {
				t.Fatalf("finish: %d/%d, exchanges %d, users %d", ok.Code, denied.Code, calls.Load(), users.Load())
			}
			cookies := ok.Result().Cookies()
			if len(cookies) != 1 || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].Name != sessionCookie || cookies[0].Path != "/" || cookies[0].SameSite != http.SameSiteLaxMode || !loginToken(cookies[0].Value) {
				t.Fatal("unsafe session cookie")
			}
			token := cookies[0].Value
			info := request(h, "GET", "/v1/session", "", token)
			tag := sessionTagForToken(token)
			if info.Code != 200 || !strings.Contains(info.Body.String(), tag) || strings.TrimSpace(ok.Body.String()) != loginJSON(map[string]string{"session_id": tag}) {
				t.Fatal("wrong session response")
			}
			if request(h, "GET", "/v1/session", "", old).Code != 401 || request(h, "POST", "/auth/logout", "", token).Code != 204 || request(h, "GET", "/v1/session", "", token).Code != 401 {
				t.Fatal("session lifecycle")
			}
		})
	}
}

func TestSocialLoginRejectsInvalidClaims(t *testing.T) {
	signer, keys := loginTestKey(t)
	untrusted, _ := loginTestKey(t)
	var raw string
	c := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "www.googleapis.com" {
			return loginResponse(keys), nil
		}
		return loginResponse(map[string]string{"id_token": raw, "access_token": "unit"}), nil
	})}
	db := fakeSocialOwner(func(_, _ string) (int64, error) { t.Fatal("unverified identity reached database"); return 0, nil })
	l := newSocialLogin(Config{Origin: testOrigin, GoogleLoginID: "test-client", GoogleLoginSecret: "test-secret"}, db, c)
	f := loginFlow{provider: "google", code: "test", nonce: opaque()}
	for _, tc := range []struct {
		name  string
		value any
	}{
		{"iss", "https://appleid.apple.com"}, {"aud", "other-client"}, {"aud", []string{"test-client", "other-client"}}, {"azp", "wrong-client"},
		{"nonce", opaque()}, {"nonce", ""}, {"exp", time.Now().Add(-time.Hour).Unix()}, {"iat", time.Now().Add(5 * time.Minute).Unix()},
		{"sub", ""}, {"sub", " invalid "}, {"sub", strings.Repeat("x", 256)}, {"signature", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claims := map[string]any{"iss": "https://accounts.google.com", "aud": "test-client", "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(), "sub": "ok", "nonce": f.nonce}
			key := signer
			if tc.name == "signature" {
				key = untrusted
			} else {
				claims[tc.name] = tc.value
			}
			var err error
			raw, err = jwt.Signed(key).Claims(claims).Serialize()
			if err != nil {
				t.Fatal(err)
			}
			if _, err = l.identify(t.Context(), f); err != errUnauthenticated {
				t.Fatal("expected credential rejection", err)
			}
		})
	}
}

func TestSocialLoginRequestBoundaries(t *testing.T) {
	s := testServer(t, nil, "")
	h := s.routes()
	cfg := Config{Origin: testOrigin, GoogleLoginID: "test-client", GoogleLoginSecret: "test-secret", AppleLoginID: "not-configured"}
	s.social = newSocialLogin(cfg, nil, nil)
	const start = "/v1/auth/start"
	challenge := opaque()
	apple := loginJSON(map[string]string{"provider": "apple", "challenge": challenge})
	google := loginJSON(map[string]string{"provider": "google", "challenge": challenge})
	if request(h, "POST", start, apple, "").Code != 501 || request(h, "GET", "/auth/github", "", "").Code != 302 {
		t.Fatal("disabled provider impacted another login")
	}
	r := httptest.NewRequest("POST", testOrigin+start, strings.NewReader(google))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("missing Origin")
	}
	for _, bad := range []string{"{}", google + " {}", strings.Repeat(" ", 2048) + google, strings.Replace(google, "google", "unknown", 1), strings.Replace(google, challenge, "wrong", 1)} {
		if request(h, "POST", start, bad, "").Code != 400 {
			t.Fatal("malformed login")
		}
	}
	q, v := loginTestStart(t, h, "google")
	state := q.Get("state")
	cancel := loginTestCallback(h, "google", url.Values{"state": {state}, "error": {"access_denied"}, "error_description": {"sensitive"}})
	if cancel.Code != 303 || cancel.Header().Get("Location") != loginReturn+"cancelled=1&state="+state {
		t.Fatal("cancellation handoff")
	}
	if loginTestCallback(h, "google", url.Values{"state": {state}, "code": {"test"}}).Code != 401 {
		t.Fatal("cancelled flow reused")
	}
	failed, _ := loginTestStart(t, h, "google")
	failedState := failed.Get("state")
	redirect := loginTestCallback(h, "google", url.Values{"state": {failedState}, "error": {"server_error"}, "error_description": {"sensitive"}})
	if redirect.Code != 303 || redirect.Header().Get("Location") != loginReturn+"failed=1&state="+failedState {
		t.Fatal("provider failure should be distinct from cancellation")
	}
	other := opaque()
	s.social.flows[other] = loginFlow{provider: "google", ticket: opaque(), challenge: oauth2.S256ChallengeFromVerifier(v), expires: time.Now().Add(-time.Second)}
	if _, ok := s.social.consume(other, s.social.flows[other].ticket, v); ok {
		t.Fatal("expired handoff")
	}
	s.social.starts = 300
	if request(h, "POST", start, google, "").Code != 429 {
		t.Fatal("missing rate limit")
	}
}

func TestGitHubCannotClaimSocialIdentity(t *testing.T) {
	s := testServer(t, nil, "")
	s.auth.client = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "github.com" {
			return loginResponse(map[string]string{"access_token": "test"}), nil
		}
		return loginResponse(map[string]int64{"id": socialOwnerBase}), nil
	})}
	r := httptest.NewRequest("GET", testOrigin+callback, nil)
	if _, err := s.auth.exchange(r, "code", "verifier"); err == nil {
		t.Fatal("accepted reserved owner range")
	}
}
