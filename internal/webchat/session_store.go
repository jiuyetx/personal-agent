package webchat

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// The store only receives keyed digests, never bearer cookies.
type sessionStore interface {
	replaceSession(ctx context.Context, previous, digest string, owner int64) error
	sessionOwner(ctx context.Context, digest string) (int64, error)
	revokeSession(ctx context.Context, digest string) error
}

func scopeSession(ctx context.Context, tx pgx.Tx, digest string) error {
	_, err := tx.Exec(ctx, "SELECT set_config('webchat.session_digest', $1, true)", digest)
	return err
}

func deleteSession(ctx context.Context, tx pgx.Tx, digest string) error {
	if err := scopeSession(ctx, tx, digest); err != nil {
		return err
	}
	var owner int64
	err := tx.QueryRow(ctx, "DELETE FROM webchat.sessions WHERE token_digest=$1 RETURNING owner_id", digest).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "SELECT set_config('webchat.owner_id',$1,true)", strconv.FormatInt(owner, 10)); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "DELETE FROM webchat.push_devices WHERE owner_id=$1 AND session_digest=$2", owner, digest)
	return err
}

func (s *store) replaceSession(ctx context.Context, previous, digest string, owner int64) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Serialize the global capacity check before taking any row locks.
		// Otherwise pruning and rotating expired cookies can deadlock.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock('webchat.sessions'::regclass::bigint)"); err != nil {
			return err
		}
		if previous != "" {
			if err := deleteSession(ctx, tx, previous); err != nil {
				return err
			}
		}
		if err := scopeSession(ctx, tx, digest); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO webchat.sessions (token_digest, owner_id, expires_at)
			VALUES ($1, $2, statement_timestamp() + $3 * interval '1 second')`, digest, owner, lifetime.Seconds())
		return err
	})
}

func (s *store) sessionOwner(ctx context.Context, digest string) (int64, error) {
	var owner int64
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := scopeSession(ctx, tx, digest); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT owner_id FROM webchat.sessions
			WHERE token_digest=$1 AND expires_at > statement_timestamp()`, digest).Scan(&owner)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errUnauthenticated
	}
	return owner, err
}

func (s *store) revokeSession(ctx context.Context, digest string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		return deleteSession(ctx, tx, digest)
	})
}
