package webchat

import (
	"context"
	"errors"
	"net/http"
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
	Created int64          `json:"created_at"`
	Decided int64          `json:"decided_at,omitempty"`
	Preview *actionPreview `json:"preview,omitempty"`
	Receipt *actionReceipt `json:"receipt,omitempty"`
}

type actionPreview struct {
	Account    string `json:"account"`
	To         string `json:"to,omitempty"`
	Subject    string `json:"subject,omitempty"`
	Body       string `json:"body,omitempty"`
	Title      string `json:"title,omitempty"`
	Start      string `json:"start,omitempty"`
	End        string `json:"end,omitempty"`
	MessageID  string `json:"message_id,omitempty"`
	MailAction string `json:"mail_action,omitempty"`
}

func apiActionOf(x actionRow, r *actionReceipt) apiAction {
	out := apiAction{ID: x.ID, Kind: x.Kind, Status: x.Status, Summary: x.Summary,
		Source: x.Source, Created: x.Created.Unix(), Receipt: r}
	if x.Decided != nil {
		out.Decided = x.Decided.Unix()
	}
	if out.Status == "executing" && x.Decided != nil && time.Since(*x.Decided) > 90*time.Second {
		out.Status = "uncertain"
		out.Receipt = &actionReceipt{Error: "无法确认外部操作结果。请先在原应用核对。"}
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
		if err == nil && row.Status == "pending" && s.googleApps != nil {
			rec, lookup := s.googleConn(ctx, owner, actionKindConnector(row.Kind), p.Account)
			if lookup == nil && rec.Account.Mode == "manage" {
				out.Preview = &actionPreview{rec.Account.Email, p.To, p.Subject, p.Body, p.Title, p.Start, p.End, p.MessageID, p.MailAction}
			}
		}
		return out, err
	case r.Method == "POST" && id != "":
		if !validID.MatchString(id) {
			return nil, errMissing
		}
		var body struct {
			Action string `json:"action"`
			Force  bool   `json:"force"`
		}
		if !decodeBody(r, &body) {
			return nil, errInvalid
		}
		if body.Action == "cancel" {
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
		}
		if body.Action != "approve" {
			return nil, errInvalid
		}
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
		return nil, errMethod
	}
}
