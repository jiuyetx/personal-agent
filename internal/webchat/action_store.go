package webchat

import (
	"context"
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
	Tainted bool       `json:"tainted,omitempty"`
	Created time.Time  `json:"created_at"`
	Decided *time.Time `json:"decided_at,omitempty"`
}

// actionPayload is the sealed proposal. Account is a google_connections id;
// gmail fields mirror connectorRequest, calendar fields are RFC 3339.
type actionPayload struct {
	Account      string `json:"account"`
	To           string `json:"to,omitempty"`
	Subject      string `json:"subject,omitempty"`
	Body         string `json:"body,omitempty"`
	ReplyToID    string `json:"reply_to_id,omitempty"`
	Thread       string `json:"thread,omitempty"`
	Reference    string `json:"reference,omitempty"`
	EventID      string `json:"event_id,omitempty"`
	Title        string `json:"title,omitempty"`
	Start        string `json:"start,omitempty"`
	End          string `json:"end,omitempty"`
	ReminderList string `json:"reminder_list,omitempty"`
	DueAt        string `json:"due_at,omitempty"`
	Notes        string `json:"notes,omitempty"`
	MessageID    string `json:"message_id,omitempty"`
	MailAction   string `json:"mail_action,omitempty"`
	Force        bool   `json:"force,omitempty"`
}

// actionReceipt records the execution outcome. Conflicts lists overlapping
// calendar events when an approval was refused for a double booking.
type actionReceipt struct {
	OK               bool     `json:"ok"`
	Detail           string   `json:"detail,omitempty"`
	Error            string   `json:"error,omitempty"`
	Conflicts        []string `json:"conflicts,omitempty"`
	ClientClaimToken string   `json:"client_claim_token,omitempty"`
}

func actionBinding(owner int64, id string) []byte {
	return []byte(fmt.Sprintf("webchat/action/v1/%d/%s", owner, id))
}

func (s *store) actionSeal(owner int64, id string, p actionPayload) ([]byte, error) {
	return s.sealJSON(actionBinding(owner, id), p)
}

const actionFields = "id,kind,status,summary,source,tainted,created_at,decided_at"

func scanAction(row pgx.Row, x *actionRow) error {
	return row.Scan(&x.ID, &x.Kind, &x.Status, &x.Summary, &x.Source, &x.Tainted, &x.Created, &x.Decided)
}

func (s *store) actionCreate(ctx context.Context, owner int64, id, kind, summary, source string, payload []byte) (actionRow, error) {
	return s.actionCreateTainted(ctx, owner, id, kind, summary, source, payload, false)
}

func (s *store) actionCreateTainted(ctx context.Context, owner int64, id, kind, summary, source string, payload []byte, tainted bool) (actionRow, error) {
	var x actionRow
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		var pending int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM webchat.actions WHERE owner_id=$1 AND status='pending'", owner).Scan(&pending); err != nil {
			return err
		}
		if pending >= actionPendingLimit {
			return errors.New("pending action limit reached")
		}
		return scanAction(tx.QueryRow(ctx, `INSERT INTO webchat.actions(owner_id,id,kind,status,summary,source,tainted,payload)
			VALUES($1,$2,$3,'pending',$4,$5,$6,$7) RETURNING `+actionFields,
			owner, id, kind, summary, source, tainted, payload), &x)
	})
	return x, err
}

// actionList returns the newest actions with receipts opened for display.
func (s *store) actionList(ctx context.Context, owner int64) ([]apiAction, error) {
	return ownerRows(ctx, s, owner, `SELECT `+actionFields+`,receipt FROM webchat.actions
		WHERE owner_id=$1 ORDER BY (status='pending') DESC, created_at DESC, id LIMIT 100`, func(row pgx.CollectableRow) (apiAction, error) {
		var x actionRow
		var sealed []byte
		if err := row.Scan(&x.ID, &x.Kind, &x.Status, &x.Summary, &x.Source, &x.Tainted, &x.Created, &x.Decided, &sealed); err != nil {
			return apiAction{}, err
		}
		receipt := s.actionReceipt(owner, x.ID, sealed)
		if receipt != nil && !receipt.OK && receipt.Detail == "" && receipt.Error == "" && len(receipt.Conflicts) == 0 {
			receipt = nil
		}
		return apiActionOf(x, receipt), nil
	})
}

func (s *store) actionReceipt(owner int64, id string, sealed []byte) *actionReceipt {
	var r actionReceipt
	if len(sealed) == 0 || s.openJSON(actionBinding(owner, id), sealed, &r) != nil {
		return nil
	}
	return &r
}

// actionGet loads one action with its decrypted payload and receipt.
func (s *store) actionGet(ctx context.Context, owner int64, id string) (actionRow, actionPayload, *actionReceipt, error) {
	var x actionRow
	var psealed, rsealed []byte
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT "+actionFields+",payload,receipt FROM webchat.actions WHERE owner_id=$1 AND id=$2", owner, id).
			Scan(&x.ID, &x.Kind, &x.Status, &x.Summary, &x.Source, &x.Tainted, &x.Created, &x.Decided, &psealed, &rsealed)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return x, actionPayload{}, nil, errMissing
	}
	if err != nil {
		return x, actionPayload{}, nil, err
	}
	var p actionPayload
	if err := s.openJSON(actionBinding(owner, id), psealed, &p); err != nil {
		return x, actionPayload{}, nil, err
	}
	return x, p, s.actionReceipt(owner, id, rsealed), nil
}

// A durable pending → executing claim happens before any external write.
// A stopped process leaves an unresolved claim, which must never be replayed.
func (s *store) actionTransition(ctx context.Context, owner int64, id, from, to string, receipt []byte) error {
	return s.scoped(ctx, owner, func(tx pgx.Tx) error {
		var summary string
		err := tx.QueryRow(ctx, `UPDATE webchat.actions SET status=$3, receipt=$4, decided_at=now()
			WHERE owner_id=$1 AND id=$2 AND status=$5 RETURNING summary`, owner, id, to, receipt, from).Scan(&summary)
		if errors.Is(err, pgx.ErrNoRows) {
			return errConflict
		}
		if err != nil || from != "executing" {
			return err
		}
		return s.workReceipt(ctx, tx, owner, id, actionOutcome(id, summary, to))
	})
}

func (s *store) actionSealReceipt(owner int64, id string, r actionReceipt) ([]byte, error) {
	return s.sealJSON(actionBinding(owner, id), r)
}
