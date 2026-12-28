package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Pending external writes proposed by the agent. Payload and receipt are
// AES-GCM sealed; summary stays plaintext for list rendering.
const actionPendingLimit = 50

type actionRow struct {
	ID      string     `json:"id"`
	Kind    string     `json:"kind"`
	Status  string     `json:"status"`
	Summary string     `json:"summary"`
	Source  string     `json:"source"`
	Created time.Time  `json:"created_at"`
	Decided *time.Time `json:"decided_at,omitempty"`
}

// actionPayload is the sealed proposal. Account is a google_connections id;
// gmail fields mirror connectorRequest, calendar fields are RFC 3339.
type actionPayload struct {
	Account    string `json:"account"`
	To         string `json:"to,omitempty"`
	Subject    string `json:"subject,omitempty"`
	Body       string `json:"body,omitempty"`
	ReplyToID  string `json:"reply_to_id,omitempty"`
	Thread     string `json:"thread,omitempty"`
	Reference  string `json:"reference,omitempty"`
	Title      string `json:"title,omitempty"`
	Start      string `json:"start,omitempty"`
	End        string `json:"end,omitempty"`
	MessageID  string `json:"message_id,omitempty"`
	MailAction string `json:"mail_action,omitempty"`
	Force      bool   `json:"force,omitempty"`
}

// actionReceipt records the execution outcome. Conflicts lists overlapping
// calendar events when an approval was refused for a double booking.
type actionReceipt struct {
	OK        bool     `json:"ok"`
	Detail    string   `json:"detail,omitempty"`
	Error     string   `json:"error,omitempty"`
	Conflicts []string `json:"conflicts,omitempty"`
}

func actionBinding(owner int64, id string) []byte {
	return []byte(fmt.Sprintf("webchat/action/v1/%d/%s", owner, id))
}

func (s *store) actionSeal(owner int64, id string, p actionPayload) ([]byte, error) {
	plain, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	return s.aead.Seal(nil, nil, plain, actionBinding(owner, id)), nil
}

func (s *store) actionOpen(owner int64, id string, sealed []byte) (actionPayload, error) {
	var p actionPayload
	plain, err := s.aead.Open(nil, nil, sealed, actionBinding(owner, id))
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal(plain, &p)
}

const actionFields = "id,kind,status,summary,source,created_at,decided_at"

func scanAction(row pgx.Row, x *actionRow) error {
	return row.Scan(&x.ID, &x.Kind, &x.Status, &x.Summary, &x.Source, &x.Created, &x.Decided)
}

func (s *store) actionCreate(ctx context.Context, owner int64, id, kind, summary, source string, payload []byte) (actionRow, error) {
	var x actionRow
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		var pending int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM webchat.actions WHERE owner_id=$1 AND status='pending'", owner).Scan(&pending); err != nil {
			return err
		}
		if pending >= actionPendingLimit {
			return errors.New("pending action limit reached")
		}
		return scanAction(tx.QueryRow(ctx, `INSERT INTO webchat.actions(owner_id,id,kind,status,summary,source,payload)
			VALUES($1,$2,$3,'pending',$4,$5,$6) RETURNING `+actionFields,
			owner, id, kind, summary, source, payload), &x)
	})
	return x, err
}

// actionList returns the newest actions with receipts opened for display.
func (s *store) actionList(ctx context.Context, owner int64) ([]actionRow, []actionReceipt, error) {
	var rows []actionRow
	var receipts [][]byte
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		q, err := tx.Query(ctx, "SELECT "+actionFields+",receipt FROM webchat.actions WHERE owner_id=$1 ORDER BY created_at DESC LIMIT 50", owner)
		if err != nil {
			return err
		}
		defer q.Close()
		for q.Next() {
			var x actionRow
			var sealed []byte
			if err := q.Scan(&x.ID, &x.Kind, &x.Status, &x.Summary, &x.Source, &x.Created, &x.Decided, &sealed); err != nil {
				return err
			}
			rows = append(rows, x)
			receipts = append(receipts, sealed)
		}
		return q.Err()
	})
	if err != nil {
		return nil, nil, err
	}
	out := make([]actionReceipt, len(rows))
	for i, sealed := range receipts {
		if len(sealed) == 0 {
			continue
		}
		plain, err := s.aead.Open(nil, nil, sealed, actionBinding(owner, rows[i].ID))
		if err == nil {
			_ = json.Unmarshal(plain, &out[i])
		}
	}
	return rows, out, nil
}

// actionGet loads one action with its decrypted payload and receipt.
func (s *store) actionGet(ctx context.Context, owner int64, id string) (actionRow, actionPayload, *actionReceipt, error) {
	var x actionRow
	var psealed, rsealed []byte
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT "+actionFields+",payload,receipt FROM webchat.actions WHERE owner_id=$1 AND id=$2", owner, id).
			Scan(&x.ID, &x.Kind, &x.Status, &x.Summary, &x.Source, &x.Created, &x.Decided, &psealed, &rsealed)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return x, actionPayload{}, nil, errMissing
	}
	if err != nil {
		return x, actionPayload{}, nil, err
	}
	p, err := s.actionOpen(owner, id, psealed)
	if err != nil {
		return x, actionPayload{}, nil, err
	}
	var receipt *actionReceipt
	if len(rsealed) > 0 {
		if plain, err := s.aead.Open(nil, nil, rsealed, actionBinding(owner, id)); err == nil {
			var r actionReceipt
			if json.Unmarshal(plain, &r) == nil {
				receipt = &r
			}
		}
	}
	return x, p, receipt, nil
}

// actionDecide moves a pending action to a terminal status with its sealed
// receipt in one scoped write. The status guard makes double approval and
// cancel-during-execution lose cleanly.
func (s *store) actionDecide(ctx context.Context, owner int64, id, status string, receipt []byte) error {
	return s.scoped(ctx, owner, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE webchat.actions SET status=$3, receipt=$4, decided_at=now()
			WHERE owner_id=$1 AND id=$2 AND status='pending'`, owner, id, status, receipt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errConflict
		}
		return nil
	})
}

func (s *store) actionSealReceipt(owner int64, id string, r actionReceipt) ([]byte, error) {
	plain, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	return s.aead.Seal(nil, nil, plain, actionBinding(owner, id)), nil
}

// actionSetPayload rewrites the sealed proposal while the action is still
// pending; used to record a forced calendar approval.
func (s *store) actionSetPayload(ctx context.Context, owner int64, id string, payload []byte) error {
	return s.scoped(ctx, owner, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "UPDATE webchat.actions SET payload=$3 WHERE owner_id=$1 AND id=$2 AND status='pending'", owner, id, payload)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errConflict
		}
		return nil
	})
}
