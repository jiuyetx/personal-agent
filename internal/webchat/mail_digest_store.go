package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

type digestStatus struct {
	Enabled bool   `json:"enabled"`
	Cutoff  int64  `json:"cutoff,omitempty"`
	Latest  string `json:"latest,omitempty"`
	Problem string `json:"problem,omitempty"`
}

func (s *store) digestSetting(ctx context.Context, owner int64, rec grantRecord, action string) (digestStatus, error) {
	var status digestStatus
	id := rec.Account.ID
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		switch action {
		case "on":
			// Serialize consent against disconnect/relink and verify that the
			// grant checked by the handler is still the one being enabled.
			var valid bool
			err := tx.QueryRow(ctx, `SELECT payload=$3 FROM webchat.google_connections
				WHERE owner_id=$1 AND id=$2 FOR SHARE`, owner, id, rec.previous).Scan(&valid)
			if errors.Is(err, pgx.ErrNoRows) || err == nil && !valid {
				return errConflict
			}
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO webchat.mail_digests(owner_id,account_id,cutoff,next_run)
				VALUES($1,$2,$3,$3) ON CONFLICT DO NOTHING`, owner, id, nextDigest(time.Now())); err != nil {
				return err
			}
		case "off":
			_, err := tx.Exec(ctx, "DELETE FROM webchat.mail_digests WHERE owner_id=$1 AND account_id=$2", owner, id)
			return err
		case "status":
		default:
			return errInvalid
		}
		var cutoff time.Time
		err := tx.QueryRow(ctx, `SELECT d.cutoff,d.problem,coalesce(c.id,'') FROM webchat.mail_digests d
			LEFT JOIN webchat.conversations c ON c.owner_id=d.owner_id AND c.id=d.last_conversation
			WHERE d.owner_id=$1 AND d.account_id=$2`, owner, id).Scan(&cutoff, &status.Problem, &status.Latest)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		status.Enabled, status.Cutoff = true, cutoff.Unix()
		return err
	})
	return status, err
}

type digestJob struct {
	owner          int64
	account, lease string
	cutoff         time.Time
}

func (s *store) claimDigest(ctx context.Context) (digestJob, error) {
	var j digestJob
	err := s.db.QueryRow(ctx, "SELECT owner_id, account_id, lease::text FROM webchat.claim_mail_digest()").
		Scan(&j.owner, &j.account, &j.lease)
	return j, err
}

func (j digestJob) aad() []byte {
	return []byte(fmt.Sprintf("webchat/mail-digest/v1/%d/%s/%d", j.owner, j.account, j.cutoff.Unix()))
}

func (s *store) loadDigest(ctx context.Context, j *digestJob) (digestProgress, error) {
	var progress digestProgress
	err := s.scoped(ctx, j.owner, func(tx pgx.Tx) error {
		var data []byte
		if err := tx.QueryRow(ctx, `SELECT cutoff,state FROM webchat.mail_digests
			WHERE owner_id=$1 AND account_id=$2 AND lease=$3`, j.owner, j.account, j.lease).Scan(&j.cutoff, &data); err != nil {
			return err
		}
		if data != nil {
			plain, err := s.aead.Open(nil, nil, data, j.aad())
			if err != nil || json.Unmarshal(plain, &progress) != nil {
				return errDenied
			}
		}
		return nil
	})
	return progress, err
}

// Recheck consent after the Gmail read, before sending excerpts to the
// model. saveDigest checks the same lease again when publishing the report.
func (s *store) checkDigestLease(ctx context.Context, j digestJob) error {
	return s.scoped(ctx, j.owner, func(tx pgx.Tx) error {
		var ok bool
		return tx.QueryRow(ctx, `SELECT true FROM webchat.mail_digests
			WHERE owner_id=$1 AND account_id=$2 AND lease=$3`, j.owner, j.account, j.lease).Scan(&ok)
	})
}

func carryAAD(owner int64, account string) []byte {
	return []byte(fmt.Sprintf("webchat/mail-digest-carry/v1/%d/%s", owner, account))
}

// loadDigestCarry opens the sealed carry-over set for the claimed job. It
// runs inside the owner's scope like loadDigest; the lease check happens
// separately before any Gmail reads.
func (s *store) loadDigestCarry(ctx context.Context, j digestJob) ([]carryItem, error) {
	var data []byte
	err := s.scoped(ctx, j.owner, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT carry FROM webchat.mail_digests
			WHERE owner_id=$1 AND account_id=$2 AND lease=$3`, j.owner, j.account, j.lease).Scan(&data)
	})
	if err != nil {
		return nil, err
	}
	if data == nil {
		return nil, nil
	}
	plain, err := s.aead.Open(nil, nil, data, carryAAD(j.owner, j.account))
	if err != nil {
		return nil, errDenied
	}
	var items []carryItem
	if json.Unmarshal(plain, &items) != nil {
		return nil, errDenied
	}
	return items, nil
}

// The lease is invalidated by disabling, replacing a grant or another worker
// reclaiming an expired job. The new conversation and the next cutoff commit
// together, so even an ambiguous commit result cannot duplicate a report.
// carry replaces the previous set only on completion.
func (s *store) saveDigest(ctx context.Context, j digestJob, p digestProgress, report turn, carry []carryItem) error {
	return s.scoped(ctx, j.owner, func(tx pgx.Tx) error {
		if p.Page != "" {
			raw, err := json.Marshal(p)
			if err != nil {
				return err
			}
			data := s.aead.Seal(nil, nil, raw, j.aad())
			_, err = tx.Exec(ctx, `UPDATE webchat.mail_digests SET lease=NULL, next_run=now(), state=$4, problem=''
				WHERE owner_id=$1 AND account_id=$2 AND lease=$3`, j.owner, j.account, j.lease, data)
			return err
		}
		var carryData []byte
		if len(carry) > 0 {
			raw, err := json.Marshal(carry)
			if err != nil {
				return err
			}
			carryData = s.aead.Seal(nil, nil, raw, carryAAD(j.owner, j.account))
		}
		id := randomID()
		tag, err := tx.Exec(ctx, `UPDATE webchat.mail_digests SET lease=NULL, cutoff=$4, next_run=$4,
			last_conversation=$5, state=NULL, carry=$6, problem='' WHERE owner_id=$1 AND account_id=$2 AND lease=$3`,
			j.owner, j.account, j.lease, j.cutoff.Add(24*time.Hour), id, carryData)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		if err := s.appendTurnTx(ctx, tx, j.owner, id, report); err != nil {
			return err
		}
		return s.recordAgentEvent(ctx, tx, j.owner, eventID("digest", id), false, true,
			agentEvent{Target: id, TargetKind: "turn", Revision: report.Revision})
	})
}

func (s *store) retryDigest(ctx context.Context, j digestJob, problem string, resetPage bool) error {
	return s.scoped(ctx, j.owner, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE webchat.mail_digests SET lease=NULL, problem=$4,
			state=CASE WHEN $5 THEN NULL ELSE state END,
			next_run=now()+CASE WHEN $4='reconnect' THEN interval '12 hours' ELSE interval '5 minutes' END
			WHERE owner_id=$1 AND account_id=$2 AND lease=$3`, j.owner, j.account, j.lease, problem, resetPage)
		return err
	})
}
