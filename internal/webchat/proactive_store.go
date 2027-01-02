package webchat

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	proactivePriorityMail     = "priority_mail"
	proactiveCalendarConflict = "calendar_conflict"
	proactiveActionPrefix     = "proactive:"
)

type proactivePayload struct {
	GrantEpoch       string   `json:"grant_epoch"`
	MailID           string   `json:"mail_id,omitempty"`
	CalendarEventIDs []string `json:"calendar_event_ids,omitempty"`
}

type proactiveClaim struct {
	OwnerID      int64
	ID           string
	ClaimedUntil time.Time
}

type proactiveEvent struct {
	AccountID string
	Kind      string
	Payload   proactivePayload
}

func proactiveBinding(owner int64, key string) []byte {
	return fmt.Appendf(nil, "webchat/proactive/v1/%d/%s", owner, key)
}

func validProactivePayload(kind string, payload proactivePayload) bool {
	switch kind {
	case proactivePriorityMail:
		return payload.MailID != "" && len(payload.CalendarEventIDs) == 0
	case proactiveCalendarConflict:
		return payload.MailID == "" && len(payload.CalendarEventIDs) == 2 &&
			payload.CalendarEventIDs[0] != "" && payload.CalendarEventIDs[1] != "" &&
			payload.CalendarEventIDs[0] != payload.CalendarEventIDs[1]
	default:
		return false
	}
}

// Keep the account locked through the write. OAuth refresh keeps the epoch;
// disconnect and explicit reauthorization invalidate work from the old epoch.
func (s *store) checkProactiveGrantTx(ctx context.Context, tx pgx.Tx, owner int64, accountID, epoch string) error {
	var sealed []byte
	err := tx.QueryRow(ctx, `SELECT payload FROM webchat.google_connections
		WHERE owner_id=$1 AND id=$2 FOR SHARE`, owner, accountID).Scan(&sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return errConflict
	}
	if err != nil {
		return err
	}
	var grant grantRecord
	if s.openJSON(connectionAAD(owner, accountID), sealed, &grant) != nil ||
		grant.Account.ID != accountID || grant.Token == nil || epoch == "" || grant.Epoch != epoch {
		return errConflict
	}
	return nil
}

// Keep terminal rows so the same source cannot be enqueued a second time.
func (s *store) enqueueProactive(ctx context.Context, owner int64, accountID, epoch, kind, sourceKey string, payload proactivePayload) (bool, error) {
	if !validID.MatchString(accountID) || epoch == "" || sourceKey == "" || len(sourceKey) > 1024 ||
		!validProactivePayload(kind, payload) {
		return false, errInvalid
	}
	key := fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s/%s/%s", accountID, kind, sourceKey)))
	payload.GrantEpoch = epoch
	sealed, err := s.sealJSON(proactiveBinding(owner, key), payload)
	if err != nil {
		return false, err
	}
	if len(sealed) > 16384 {
		return false, errInvalid
	}
	var inserted bool
	err = s.scoped(ctx, owner, func(tx pgx.Tx) error {
		if err := s.checkProactiveGrantTx(ctx, tx, owner, accountID, epoch); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO webchat.proactive_events
			(owner_id,id,account_id,dedupe_key,kind,payload) VALUES ($1,$2,$3,$4,$5,$6)
			ON CONFLICT (owner_id,dedupe_key) DO NOTHING`, owner, randomID(), accountID, key, kind, sealed)
		inserted = tag.RowsAffected() == 1
		return err
	})
	return inserted && err == nil, err
}

func (s *store) claimProactive(ctx context.Context, limit int, owners []int64) ([]proactiveClaim, error) {
	if limit < 1 || limit > 16 || len(owners) > 32 {
		return nil, errInvalid
	}
	if len(owners) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query(ctx, "SELECT owner_id,id,claimed_until FROM webchat.claim_proactive_events($1,$2)", limit, owners)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (proactiveClaim, error) {
		var claim proactiveClaim
		err := row.Scan(&claim.OwnerID, &claim.ID, &claim.ClaimedUntil)
		return claim, err
	})
}

func (s *store) loadProactiveClaim(ctx context.Context, claim proactiveClaim) (proactiveEvent, error) {
	var event proactiveEvent
	err := s.scoped(ctx, claim.OwnerID, func(tx pgx.Tx) error {
		var key string
		var sealed []byte
		err := tx.QueryRow(ctx, `SELECT account_id,kind,dedupe_key,payload FROM webchat.proactive_events
			WHERE owner_id=$1 AND id=$2 AND status='claimed'
				AND claimed_until=$3 AND claimed_until>statement_timestamp()`,
			claim.OwnerID, claim.ID, claim.ClaimedUntil).Scan(&event.AccountID, &event.Kind, &key, &sealed)
		if errors.Is(err, pgx.ErrNoRows) {
			return errConflict
		}
		if err != nil {
			return err
		}
		return s.openJSON(proactiveBinding(claim.OwnerID, key), sealed, &event.Payload)
	})
	return event, err
}

// The caller can use this transition in the same transaction as action creation.
func (s *store) finishProactiveTx(ctx context.Context, tx pgx.Tx, claim proactiveClaim, ok bool) error {
	status := "failed"
	if ok {
		status = "completed"
	}
	tag, err := tx.Exec(ctx, `UPDATE webchat.proactive_events SET status=$4,claimed_until=NULL
		WHERE owner_id=$1 AND id=$2 AND status='claimed'
			AND claimed_until=$3 AND claimed_until>statement_timestamp()`, claim.OwnerID, claim.ID, claim.ClaimedUntil, status)
	if err == nil && tag.RowsAffected() != 1 {
		return errConflict
	}
	return err
}

// The caller revokes the grant and its uncommitted work in the same owner transaction.
func (s *store) revokeProactiveTx(ctx context.Context, tx pgx.Tx, owner int64, accountID string) error {
	if _, err := tx.Exec(ctx, `UPDATE webchat.proactive_events SET status='revoked',claimed_until=NULL
		WHERE owner_id=$1 AND account_id=$2 AND status IN ('pending','claimed')`, owner, accountID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE webchat.actions a SET status='cancelled',decided_at=statement_timestamp()
		WHERE a.owner_id=$1 AND a.status='pending' AND EXISTS (
			SELECT 1 FROM webchat.proactive_events e
			WHERE e.owner_id=a.owner_id AND e.account_id=$2 AND a.source=$3 || e.id
		)`, owner, accountID, proactiveActionPrefix)
	return err
}
