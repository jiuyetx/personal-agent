package webchat

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Exercise the deployed login and request paths with independent pools and
// the same embedded migration sequence used before a service restart.
func checkSessionRestart(t *testing.T, cfg Config, db *store, admin *pgx.Conn) {
	ctx := t.Context()
	cfg.OperatorID = 1234
	a, err := newAuth(cfg, db)
	if err != nil {
		t.Fatal(err)
	}
	issue := func(owner int64, previous string) string {
		t.Helper()
		r := httptest.NewRequest("GET", testOrigin+callback, nil)
		if previous != "" {
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: previous})
		}
		w := httptest.NewRecorder()
		token := a.issue(w, r, owner)
		cookies := w.Result().Cookies()
		if token == "" || len(cookies) != 1 || cookies[0].Value != token || cookies[0].MaxAge != int(lifetime.Seconds()) {
			t.Fatal("session issuance failed")
		}
		return token
	}
	old := issue(10, "")
	first := issue(cfg.OperatorID, old)
	second := issue(socialOwnerBase+1, "")
	var digest string
	var remaining float64
	if err := admin.QueryRow(ctx, `SELECT token_digest, extract(epoch FROM expires_at - now())::float8
		FROM webchat.sessions WHERE owner_id=$1`, cfg.OperatorID).Scan(&digest, &remaining); err != nil ||
		digest != a.digest(first) || strings.Contains(digest, first) || remaining <= (lifetime-time.Minute).Seconds() || remaining > lifetime.Seconds() {
		t.Fatal("stored session digest or expiry", err)
	}
	// A failed rotation must not invalidate the pre-existing cookie.
	if err := db.replaceSession(ctx, digest, a.digest(opaque()), 0); err == nil {
		t.Fatal("accepted invalid account")
	}
	if err := pgx.BeginFunc(ctx, db.db, func(tx pgx.Tx) error {
		if err := scopeSession(ctx, tx, digest); err != nil {
			return err
		}
		var n int
		var owner int64
		if err := tx.QueryRow(ctx, "SELECT count(*), min(owner_id) FROM webchat.sessions").Scan(&n, &owner); err != nil || n != 1 || owner != cfg.OperatorID {
			t.Fatal("session lookup crossed accounts", err)
		}
		result, err := tx.Exec(ctx, "DELETE FROM webchat.sessions WHERE token_digest=$1", a.digest(second))
		if err != nil || result.RowsAffected() != 0 {
			t.Fatal("cross-session deletion", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var visible int
	if err := db.db.QueryRow(ctx, "SELECT count(*) FROM webchat.sessions").Scan(&visible); err != nil || visible != 0 {
		t.Fatal("session scope leaked through pool", err)
	}
	if err := ApplyMigrations(ctx, admin); err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, h http.Handler, token string, want int) {
		t.Helper()
		w := request(h, "GET", "/v1/session", "", token)
		if w.Code != want || (want == 200 && !strings.Contains(w.Body.String(), sessionTagForToken(token))) {
			t.Fatalf("session response %d, want %d with original tag", w.Code, want)
		}
	}
	t.Run("AfterMigration", func(t *testing.T) {
		h, closeDB, err := Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer closeDB()
		check(t, h, old, 401)
		check(t, h, opaque(), 401)
		check(t, h, first, 200)
		check(t, h, second, 200)
		if request(h, "GET", "/v1/traces", "", first).Code != 200 || request(h, "GET", "/v1/traces", "", second).Code != 403 {
			t.Fatal("account changed across restart")
		}
		w := request(h, "POST", "/auth/logout", "", first)
		cookies := w.Result().Cookies()
		if w.Code != 204 || len(cookies) != 1 || cookies[0].MaxAge >= 0 {
			t.Fatal("logout failed")
		}
	})
	h, closeAgain, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeAgain()
	check(t, h, first, 401)
	check(t, h, second, 200)
	if _, err := admin.Exec(ctx, "UPDATE webchat.sessions SET expires_at=now() WHERE token_digest=$1", a.digest(second)); err != nil {
		t.Fatal(err)
	}
	check(t, h, second, 401)
	// A later login prunes expired rows even though pa_webchat cannot list them.
	third := issue(11, "")
	check(t, h, third, 200)
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM webchat.sessions").Scan(&visible); err != nil || visible != 1 {
		t.Fatal("stale session was not removed", err)
	}
}

func TestSessionStoreFailureDoesNotExpireCookie(t *testing.T) {
	s := testServer(t, nil, "")
	token := signIn(s, 12)
	h := s.routes()
	working := s.auth.sessions
	s.auth.sessions = failingSessions{sessionStore: working, lookupFails: true}
	if w := request(h, "GET", "/v1/session", "", token); w.Code != 503 || len(w.Result().Cookies()) != 0 {
		t.Fatal("temporary failure reported as expired session")
	}
	s.auth.sessions = failingSessions{sessionStore: working}
	if w := request(h, "POST", "/auth/logout", "", token); w.Code != 503 || len(w.Result().Cookies()) != 0 {
		t.Fatal("reported successful logout on storage failure")
	}
	if w := request(h, "GET", "/v1/session", "", token); w.Code != 200 {
		t.Fatal("valid cookie did not recover")
	}
}

type failingSessions struct {
	sessionStore
	lookupFails bool
}

func (f failingSessions) sessionOwner(ctx context.Context, digest string) (int64, error) {
	if f.lookupFails {
		return 0, errors.New("store unavailable")
	}
	return f.sessionStore.sessionOwner(ctx, digest)
}

func (f failingSessions) revokeSession(context.Context, string) error {
	return errors.New("store unavailable")
}
