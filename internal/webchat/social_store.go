package webchat

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"

	"github.com/jackc/pgx/v5"
)

// Keep this range in sync with migration 005 and the GitHub identity guard.
const socialOwnerBase int64 = 1 << 52

// Only call after verifying the issuer, audience and subject of an ID token.
// Provider names are fixed, subjects are case sensitive and email is never used.
func (s *store) socialOwner(ctx context.Context, provider, subject string) (int64, error) {
	if (provider != "apple" && provider != "google") || len(subject) == 0 || len(subject) > 255 {
		return 0, errInvalid
	}
	for _, ch := range subject {
		if ch < 0x21 || ch > 0x7e {
			return 0, errInvalid
		}
	}
	mac := hmac.New(sha256.New, s.socialKey)
	mac.Write([]byte(provider + "\x00" + subject))
	digest := hex.EncodeToString(mac.Sum(nil))

	var owner int64
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('webchat.social_digest', $1, true)", digest); err != nil {
			return err
		}
		// Ordinary logins consume no sequence values. Two first logins can
		// race; the separate read sees the winner after ON CONFLICT waits.
		if _, err := tx.Exec(ctx, `INSERT INTO webchat.social_identities(subject_digest)
			SELECT $1 WHERE NOT EXISTS (SELECT 1 FROM webchat.social_identities WHERE subject_digest=$1)
			ON CONFLICT (subject_digest) DO NOTHING`, digest); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "SELECT owner_id FROM webchat.social_identities WHERE subject_digest=$1", digest).Scan(&owner)
	})
	if err != nil {
		return 0, err
	}
	if owner < socialOwnerBase || owner >= 1<<53 {
		return 0, errDenied
	}
	return owner, nil
}
