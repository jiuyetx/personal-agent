package webchat

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"
)

type linkedAccount struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Email string `json:"email"`
	Mode  string `json:"mode"`
}
type grantRecord struct {
	Account  linkedAccount
	Token    *oauth2.Token
	Epoch    string
	ClientID string
	revision int64
	previous []byte
}
type grantStore interface {
	connectionList(context.Context, int64, string) ([]grantRecord, error)
	saveConnection(context.Context, int64, grantRecord) error
	deleteConnection(context.Context, int64, grantRecord) error
}

func connectionAAD(owner int64, id string) []byte {
	return []byte(fmt.Sprintf("webchat/connectors/v1/%d/%s", owner, id))
}

func (s *store) connectionList(ctx context.Context, owner int64, id string) ([]grantRecord, error) {
	var result []grantRecord
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "SELECT id,payload,revision FROM webchat.google_connections WHERE owner_id=$1 AND ($2='' OR id=$2) ORDER BY id", owner, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key string
			var payload []byte
			var rec grantRecord
			if err := rows.Scan(&key, &payload, &rec.revision); err != nil {
				return err
			}
			raw, err := s.aead.Open(nil, nil, payload, connectionAAD(owner, key))
			if err != nil || json.Unmarshal(raw, &rec) != nil || rec.Account.ID != key || rec.Token == nil || rec.Epoch == "" {
				return errDenied
			}
			rec.previous = payload
			result = append(result, rec)
		}
		return rows.Err()
	})
	return result, err
}

// Only an explicit OAuth finish can insert. A stale refresh can neither
// resurrect a removed account nor overwrite a newer authorization. Compare
// the original ciphertext too since revisions restart after remove + relink.
func (s *store) saveConnection(ctx context.Context, owner int64, g grantRecord) error {
	raw, err := json.Marshal(g)
	if err != nil {
		return err
	}
	id := g.Account.ID
	payload := s.aead.Seal(nil, nil, raw, connectionAAD(owner, id))
	return s.scoped(ctx, owner, func(tx pgx.Tx) error {
		if g.revision == 0 {
			_, e := tx.Exec(ctx, `INSERT INTO webchat.google_connections(owner_id,id,payload) VALUES($1,$2,$3)
                ON CONFLICT(owner_id,id) DO UPDATE SET payload=excluded.payload,revision=webchat.google_connections.revision+1`, owner, id, payload)
			if e != nil {
				return e
			}
			// Reauthorization replaces the grant. Consent for background reads
			// is separate and never carries over to a new grant.
			_, e = tx.Exec(ctx, "DELETE FROM webchat.mail_digests WHERE owner_id=$1 AND account_id=$2", owner, id)
			return e
		}
		tag, e := tx.Exec(ctx, "UPDATE webchat.google_connections SET payload=$3,revision=revision+1 WHERE owner_id=$1 AND id=$2 AND revision=$4 AND payload=$5", owner, id, payload, g.revision, g.previous)
		if e == nil && tag.RowsAffected() != 1 {
			return errConflict
		}
		return e
	})
}

func (s *store) deleteConnection(ctx context.Context, owner int64, g grantRecord) error {
	return s.scoped(ctx, owner, func(tx pgx.Tx) error {
		tag, e := tx.Exec(ctx, "DELETE FROM webchat.google_connections WHERE owner_id=$1 AND id=$2 AND revision=$3 AND payload=$4", owner, g.Account.ID, g.revision, g.previous)
		if e == nil && tag.RowsAffected() != 1 {
			return errConflict
		}
		return e
	})
}
