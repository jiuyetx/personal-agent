package webchat

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"time"
)

// apiAction is the REST view of one webchat.actions row. Receipt is opened
// server-side so the app can show execution outcomes without touching keys.
type apiAction struct {
	ID      string         `json:"id"`
	Kind    string         `json:"kind"`
	Status  string         `json:"status"`
	Summary string         `json:"summary"`
	Source  string         `json:"source"`
	Tainted bool           `json:"tainted,omitempty"`
	Created int64          `json:"created_at"`
	Decided int64          `json:"decided_at,omitempty"`
	Preview *actionPreview `json:"preview,omitempty"`
	Receipt *actionReceipt `json:"receipt,omitempty"`
}

type actionPreview struct {
	Account      string `json:"account,omitempty"`
	To           string `json:"to,omitempty"`
	Subject      string `json:"subject,omitempty"`
	Body         string `json:"body,omitempty"`
	EventID      string `json:"event_id,omitempty"`
	Title        string `json:"title,omitempty"`
	Start        string `json:"start,omitempty"`
	End          string `json:"end,omitempty"`
	ReminderList string `json:"reminder_list,omitempty"`
	DueAt        string `json:"due_at,omitempty"`
	Notes        string `json:"notes,omitempty"`
	MessageID    string `json:"message_id,omitempty"`
	MailAction   string `json:"mail_action,omitempty"`
}

func apiActionOf(x actionRow, r *actionReceipt) apiAction {
	out := apiAction{ID: x.ID, Kind: x.Kind, Status: x.Status, Summary: x.Summary,
		Source: x.Source, Tainted: x.Tainted, Created: x.Created.Unix(), Receipt: r}
	if x.Decided != nil {
		out.Decided = x.Decided.Unix()
	}
	if out.Status == "executing" && x.Decided != nil && time.Since(*x.Decided) > 90*time.Second {
		out.Status = "uncertain"
		var token string
		if r != nil {
			token = r.ClientClaimToken
		}
		out.Receipt = &actionReceipt{Error: "无法确认外部操作结果。请先在原应用核对。", ClientClaimToken: token}
	}
	return out
}

// actionsAPI serves GET /v1/actions and POST /v1/actions/{id} with
// {"action":"approve"|"cancel","force":bool}. Approval executes the proposal
// synchronously; a calendar conflict answers 409 with the overlap list and
// leaves the action pending for a forced retry.
func (s *server) actionsAPI(ctx context.Context, st *store, owner int64, r *http.Request) (any, error) {
	id := r.PathValue("id")
	switch {
	case r.Method == "GET" && id == "":
		return st.actionList(ctx, owner)
	case r.Method == "GET" && id != "":
		if !validID.MatchString(id) {
			return nil, errMissing
		}
		row, p, receipt, err := st.actionGet(ctx, owner, id)
		out := apiActionOf(row, receipt)
		if err == nil && row.Status == "pending" {
			connKind := actionKindConnector(row.Kind)
			if connKind == "gmail" || connKind == "calendar" {
				if s.googleApps != nil {
					rec, lookup := s.googleConn(ctx, owner, connKind, p.Account)
					if lookup == nil && rec.Account.Mode == "manage" {
						out.Preview = &actionPreview{
							Account: rec.Account.Email, To: p.To, Subject: p.Subject, Body: p.Body,
							EventID: p.EventID, Title: p.Title, Start: p.Start, End: p.End,
							MessageID: p.MessageID, MailAction: p.MailAction,
						}
					}
				}
			} else {
				// Non-Google actions (iOS reminder, future MCP write) return a direct preview.
				out.Preview = &actionPreview{
					Account: p.Account, EventID: p.EventID, Title: p.Title, Start: p.Start, End: p.End,
					ReminderList: p.ReminderList, DueAt: p.DueAt, Notes: p.Notes,
				}
			}
		}
		return out, err
	case r.Method == "POST" && id != "":
		if !validID.MatchString(id) {
			return nil, errMissing
		}
		var body struct {
			Action     string `json:"action"`
			Force      bool   `json:"force"`
			ClaimToken string `json:"claim_token"`
			OK         bool   `json:"ok"`
			Detail     string `json:"detail"`
			Error      string `json:"error"`
		}
		if !decodeBody(r, &body) {
			return nil, errInvalid
		}
		switch body.Action {
		case "cancel":
			receipt := actionReceipt{OK: false, Error: "cancelled by user"}
			sealed, err := st.actionSealReceipt(owner, id, receipt)
			if err != nil {
				return nil, err
			}
			if err := st.actionTransition(ctx, owner, id, "pending", "cancelled", sealed); err != nil {
				return nil, err
			}
			row, _, rcp, err := st.actionGet(ctx, owner, id)
			if err != nil {
				return nil, err
			}
			return apiActionOf(row, rcp), nil
		case "claim_client":
			row, _, _, err := st.actionGet(ctx, owner, id)
			if err != nil {
				return nil, err
			}
			if row.Kind != "ios_reminder_create" {
				return nil, errInvalid
			}
			token := randomID()
			sealed, err := st.actionSealReceipt(owner, id, actionReceipt{ClientClaimToken: token})
			if err != nil {
				return nil, err
			}
			if err := st.actionTransition(ctx, owner, id, "pending", "executing", sealed); err != nil {
				return nil, err
			}
			fresh, _, rcp, err := st.actionGet(ctx, owner, id)
			if err != nil {
				return nil, err
			}
			return apiActionOf(fresh, rcp), nil
		case "complete_client":
			row, _, rcp, err := st.actionGet(ctx, owner, id)
			if err != nil {
				return nil, err
			}
			if row.Kind != "ios_reminder_create" {
				return nil, errInvalid
			}
			if row.Status != "executing" && row.Status != "uncertain" {
				return nil, errConflict
			}
			if rcp == nil || rcp.ClientClaimToken == "" ||
				subtle.ConstantTimeCompare([]byte(rcp.ClientClaimToken), []byte(strings.TrimSpace(body.ClaimToken))) != 1 {
				return nil, errDenied
			}
			target := "failed"
			if body.OK {
				target = "executed"
			}
			finalReceipt := actionReceipt{
				OK:     body.OK,
				Detail: clipRunes(strings.TrimSpace(body.Detail), 200),
				Error:  clipRunes(strings.TrimSpace(body.Error), 200),
			}
			sealed, err := st.actionSealReceipt(owner, id, finalReceipt)
			if err != nil {
				return nil, err
			}
			if err := st.actionTransition(ctx, owner, id, row.Status, target, sealed); err != nil {
				return nil, err
			}
			fresh, _, outRcp, err := st.actionGet(ctx, owner, id)
			if err != nil {
				return nil, err
			}
			return apiActionOf(fresh, outRcp), nil
		case "approve":
			_, _, err := s.executeAction(ctx, owner, id, body.Force)
			var conflict conflictError
			if errors.As(err, &conflict) {
				return nil, conflict
			}
			// A provider error can still have a recorded terminal result.
			readCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer stop()
			fresh, _, rcp, gerr := st.actionGet(readCtx, owner, id)
			if gerr != nil {
				return nil, gerr
			}
			if err != nil && fresh.Status == "pending" {
				return nil, err
			}
			return apiActionOf(fresh, rcp), nil
		default:
			return nil, errInvalid
		}

	default:
		return nil, errMethod
	}
}
