package webchat

import (
	"bytes"
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"
)

func checkConnectorIsolation(t *testing.T, db *store) {
	ctx := context.Background()
	g := grantRecord{Account: linkedAccount{"gmail", randomID(), "unit@example.test", "read"}, Token: &oauth2.Token{AccessToken: "fake-access", RefreshToken: "simulated-refresh"}, Epoch: opaque(), ClientID: "test"}
	if err := db.saveConnection(ctx, 101, g); err != nil {
		t.Fatal(err)
	}
	if err := db.saveConnection(ctx, 101, g); err != nil {
		t.Fatal(err)
	}
	got, err := db.connectionList(ctx, 101, "")
	if err != nil || len(got) != 1 || got[0].Account != g.Account || got[0].revision != 2 {
		t.Fatal("account read-back", err)
	}
	if rows, err := db.connectionList(ctx, 202, g.Account.ID); err != nil || len(rows) != 0 {
		t.Fatal("owner isolation")
	}
	if err := db.scoped(ctx, 101, func(tx pgx.Tx) error {
		var payload []byte
		if err := tx.QueryRow(ctx, "SELECT payload FROM webchat.google_connections WHERE id=$1", g.Account.ID).Scan(&payload); err != nil {
			return err
		}
		if bytes.Contains(payload, []byte(g.Account.Email)) || bytes.Contains(payload, []byte(g.Token.RefreshToken)) {
			t.Fatal("plaintext credentials")
		}
		if _, e := db.aead.Open(nil, nil, payload, connectionAAD(202, g.Account.ID)); e == nil {
			t.Fatal("owner binding")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.scoped(ctx, 202, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM webchat.google_connections").Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Fatal("RLS isolation")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.deleteConnection(ctx, 101, got[0]); err != nil {
		t.Fatal(err)
	}
	if err := db.saveConnection(ctx, 101, got[0]); err != errConflict {
		t.Fatal("stale refresh revived deleted grant", err)
	}
	// Unlink + relink resets the revision. The old record must still lose.
	g.Epoch = opaque()
	for range 2 {
		if err := db.saveConnection(ctx, 101, g); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.saveConnection(ctx, 101, got[0]); err != errConflict {
		t.Fatal("stale refresh replaced new grant", err)
	}
	if err := db.deleteConnection(ctx, 101, got[0]); err != errConflict {
		t.Fatal("stale delete removed new grant", err)
	}
	current, err := db.connectionList(ctx, 101, g.Account.ID)
	if err != nil || len(current) != 1 || current[0].Epoch != g.Epoch {
		t.Fatal("relinked grant", err)
	}
	if err := db.deleteConnection(ctx, 101, current[0]); err != nil {
		t.Fatal(err)
	}
}
