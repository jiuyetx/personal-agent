package webchat

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestSocialIdentityRejectsInvalidProviderOrSubject(t *testing.T) {
	var db store
	for _, input := range [][2]string{
		{"github", "123"}, {"Apple", "123"}, {"apple", ""},
		{"google", " "}, {"google", "id\x00x"}, {"apple", strings.Repeat("x", 256)},
	} {
		if id, err := db.socialOwner(t.Context(), input[0], input[1]); !errors.Is(err, errInvalid) || id != 0 {
			t.Fatal("invalid social identity accepted")
		}
	}
}

func checkSocialIdentityIsolation(t *testing.T, parallel, db *store, admin *pgx.Conn) {
	t.Helper()
	ctx := t.Context()
	const subject = "SameOpaqueSubject"
	const callers = 12
	var ids [callers]int64
	var errs [callers]error
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range callers {
		wg.Go(func() {
			<-start
			ids[i], errs[i] = parallel.socialOwner(ctx, "google", subject)
		})
	}
	close(start)
	wg.Wait()
	for i := range callers {
		if errs[i] != nil || ids[i] != socialOwnerBase {
			t.Fatalf("concurrent first login returned %d, %v", ids[i], errs[i])
		}
	}
	if err := ApplyMigrations(ctx, admin); err != nil {
		t.Fatal("migration on an existing identity", err)
	}
	resolve := func(provider, sub string) int64 {
		t.Helper()
		id, err := db.socialOwner(ctx, provider, sub)
		if err != nil || id < socialOwnerBase || id >= 1<<53 {
			t.Fatalf("social identity allocation %d, %v", id, err)
		}
		return id
	}
	google := resolve("google", subject)
	apple := resolve("apple", subject)
	other := resolve("google", strings.ToLower(subject))
	if google != ids[0] || google == apple || google == other || apple == other || resolve("apple", subject) != apple {
		t.Fatal("provider or subject collision, or unstable ID after reconnect")
	}
	var n int
	var digest string
	if err := admin.QueryRow(ctx, "SELECT count(*) OVER (), subject_digest FROM webchat.social_identities WHERE owner_id >= $1 ORDER BY owner_id LIMIT 1", socialOwnerBase).Scan(&n, &digest); err != nil || n != 3 || len(digest) != 64 || strings.Contains(digest, subject) {
		t.Fatal("identity row count or blinded subject", err)
	}
	if err := db.db.QueryRow(ctx, "SELECT count(*) FROM webchat.social_identities").Scan(&n); err != nil || n != 0 {
		t.Fatal("unscoped identity query disclosed records", err)
	}
	if err := pgx.BeginFunc(ctx, db.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('webchat.social_digest', $1, true)", digest); err != nil {
			return err
		}
		var owner int64
		if err := tx.QueryRow(ctx, "SELECT count(*), min(owner_id) FROM webchat.social_identities").Scan(&n, &owner); err != nil || n != 1 || owner != google {
			t.Fatal("digest scope crossed identities", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"UPDATE webchat.social_identities SET subject_digest=subject_digest",
		"DELETE FROM webchat.social_identities",
		"INSERT INTO webchat.social_identities (subject_digest) VALUES (repeat('a',64))",
		"INSERT INTO webchat.social_identities (subject_digest,owner_id) OVERRIDING SYSTEM VALUE VALUES (repeat('a',64),4503599627370888)",
	} {
		if _, err := db.db.Exec(ctx, query); err == nil || !strings.Contains(err.Error(), "42501") {
			t.Fatalf("unexpected runtime permissions for %s: %v", query, err)
		}
	}
	conversation := randomID()
	if err := db.appendTurn(ctx, google, conversation, turn{Revision: 1, Question: "question", Answer: "answer"}); err != nil {
		t.Fatal(err)
	}
	for _, otherOwner := range []int64{other, apple, 1} {
		if _, err := db.history(ctx, otherOwner, conversation, 0); !errors.Is(err, errMissing) {
			t.Fatal("conversation leaked to different account", err)
		}
	}
	if err := db.remove(ctx, google, conversation); err != nil {
		t.Fatal(err)
	}
}
