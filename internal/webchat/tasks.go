package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"strconv"
	"time"

	"personal-agent/internal/policy"
)

const (
	exportTool    = "conversation.export"
	checklistTool = "conversation.checklist"
)

var errDenied = errors.New("tool access denied")

type webDecision struct {
	policy.Decision
	Offset int64 `json:"offset_us"`
}

func (t *trace) decide(ctx context.Context, owner int64, tool string, mode policy.Mode, approved bool) policy.Effect {
	identity := strconv.FormatInt(owner, 10)
	offset := time.Since(t.Start).Microseconds()
	ctx = policy.WithRecorder(ctx, func(d policy.Decision) {
		if policy.ValidRecord(d) {
			t.Decisions = append(t.Decisions, webDecision{d, offset})
		}
	})
	return policy.Evaluate(ctx, policy.Request{Subject: identity, Owner: identity, Channel: policy.Web, Tool: tool,
		Risk: policy.Read, Mode: mode, Explicit: true, Approved: approved}).Effect
}

type task struct {
	ID           string    `json:"id"`
	Tool         string    `json:"tool"`
	Conversation string    `json:"conversation_id"`
	Revision     int64     `json:"revision"`
	Status       string    `json:"status"`
	Attempts     int       `json:"attempts"`
	Created      time.Time `json:"created_at"`
	Expires      time.Time `json:"expires_at"`
	TraceID      string    `json:"trace_id"`
	Result       string    `json:"result,omitempty"`
}
type taskList struct {
	Grants map[string]bool `json:"grants"`
	Tasks  []task          `json:"tasks"`
}
type taskRequest struct {
	Tool         string `json:"tool"`
	Conversation string `json:"conversation_id"`
	Revision     int64  `json:"revision"`
}
type grantRequest struct {
	Tool    string `json:"tool"`
	Enabled *bool  `json:"enabled"`
}
type taskAction struct {
	Action   string `json:"action"`
	Attempts *int   `json:"attempts"`
}

func readSmallJSON(w http.ResponseWriter, r *http.Request, v any) error {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return errInvalid
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil || dec.Decode(new(any)) != io.EOF {
		return errInvalid
	}
	return nil
}

func (s *server) tasks(w http.ResponseWriter, r *http.Request) {
	t := &trace{ID: randomID(), Start: time.Now()}
	write := r.Method == "POST" || r.Method == "DELETE"
	if write {
		w.Header().Set("X-Trace-Id", t.ID)
		if s.journal.record(t) != nil {
			reply(w, 503, nil)
			return
		}
	}
	var data any
	defer func() {
		if recover() != nil {
			t.Status = 500
		}
		if write {
			t.Duration = time.Since(t.Start).Microseconds()
			if s.journal.record(t) != nil {
				_ = json.NewEncoder(os.Stderr).Encode(t)
			}
		}
		reply(w, t.Status, data)
	}()
	var owner int64
	err := t.step("session", func() error {
		var err error
		owner, err = s.authorize(r)
		if err == nil && r.Header.Get("X-Webchat-Session") == "" {
			return errUnauthenticated
		}
		return err
	})
	if err == nil {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		db, ok := s.store.(*store)
		if !ok {
			t.Status = 503
			return
		}
		data, err = db.handleTask(ctx, t, owner, w, r)
	}
	t.Status = status(err)
}

func (s *store) handleTask(ctx context.Context, t *trace, owner int64, w http.ResponseWriter, r *http.Request) (any, error) {
	id := r.PathValue("id")
	if id != "" && !validID.MatchString(id) {
		return nil, errMissing
	}
	switch {
	case r.Method == "GET" || r.Method == "HEAD":
		if id == "" {
			return s.listTasks(ctx, owner)
		}
		return s.taskDetail(ctx, owner, id)
	case r.Method == "DELETE":
		t.Action = "delete"
		return nil, s.deleteTask(ctx, owner, id)
	case r.URL.Path == "/v1/grants":
		var q grantRequest
		if readSmallJSON(w, r, &q) != nil || q.Enabled == nil || (q.Tool != exportTool && q.Tool != checklistTool) {
			return nil, errInvalid
		}
		t.Action = "grant"
		if !*q.Enabled {
			t.Action = "revoke"
		}
		return nil, s.setGrant(ctx, owner, q.Tool, *q.Enabled)
	case id == "":
		t.Action = "create"
		var q taskRequest
		if readSmallJSON(w, r, &q) != nil || !validID.MatchString(q.Conversation) || q.Revision <= 0 {
			return nil, errInvalid
		}
		return s.createTask(ctx, t, owner, q)
	default:
		var q taskAction
		if readSmallJSON(w, r, &q) != nil || q.Attempts == nil {
			return nil, errInvalid
		}
		switch q.Action {
		case "approve", "reject", "cancel", "retry":
			t.Action = q.Action
		default:
			return nil, errInvalid
		}
		return s.act(ctx, t, owner, id, q)
	}
}
