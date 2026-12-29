package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"personal-agent/internal/workflow"
)

func readV2Body(w http.ResponseWriter, r *http.Request, data any) bool {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32768))
	dec.DisallowUnknownFields()
	if media != "application/json" || dec.Decode(data) != nil || dec.Decode(new(any)) != io.EOF {
		reply(w, 400, nil)
		return false
	}
	return true
}

type workflowStepView struct {
	Name     string        `json:"name"`
	Needs    []int         `json:"needs,omitempty"`
	Code     workflow.Code `json:"code,omitempty"`
	Attempts int           `json:"attempts"`
	Running  bool          `json:"running"`
	Done     bool          `json:"done"`
}

type workflowView struct {
	workflowListRow
	Steps      []workflowStepView  `json:"steps"`
	Events     []workflow.Event    `json:"events"`
	Artifacts  []workflowArtifact  `json:"artifacts"`
	Summary    *workflowArtifact   `json:"summary,omitempty"`
	Usage      workflowUsage       `json:"usage"`
	Useful     *bool               `json:"useful,omitempty"`
	Connection *connectionRequired `json:"connection,omitempty"`
	Deadline   time.Time           `json:"deadline"`
}

func workflowViewOf(v workflowState) workflowView {
	out := workflowView{
		workflowListRow: workflowListRow{ID: v.Input.ID, Kind: v.Run.Kind, Title: v.title(), Status: v.Run.Status, Created: v.Run.Created},
		Events:          v.Run.Events, Usage: v.Usage, Useful: v.Useful, Deadline: v.Run.Deadline,
	}
	if v.Run.Status == workflow.Failed {
		out.Connection = v.Connection
	}
	for _, step := range v.Run.Steps {
		out.Steps = append(out.Steps, workflowStepView{step.Name, step.Needs, step.Code, step.Attempts,
			step.Token != "", !step.Finished.IsZero()})
	}
	out.Artifacts = v.Artifacts["report"]
	if out.Artifacts == nil {
		for _, step := range v.Run.Steps {
			out.Artifacts = append(out.Artifacts, v.Artifacts[step.Name]...)
		}
	}
	if summary := v.Artifacts["summary"]; len(summary) > 0 {
		out.Summary = &summary[0]
	}
	return out
}

func (s *server) workflowsAPI(w http.ResponseWriter, r *http.Request) {
	owner, err := s.authorize(r)
	if err != nil {
		reply(w, status(err), nil)
		return
	}
	st, ok := s.store.(*store)
	if !ok {
		reply(w, 503, nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	id := r.PathValue("id")
	if id != "" && !validID.MatchString(id) {
		reply(w, 404, nil)
		return
	}
	ref := workflowRef{owner, id}
	switch {
	case r.URL.Path == "/v1/workflow-metrics":
		out, err := st.workflowMetrics(ctx, owner)
		reply(w, status(err), out)
	case (r.Method == "GET" || r.Method == "HEAD") && id == "":
		query := strings.TrimSpace(r.URL.Query().Get("q"))
		if len(query) > 240 {
			reply(w, 400, nil)
			return
		}
		out, err := st.workflowList(ctx, owner)
		if err == nil && query != "" {
			out, err = st.workflowSearch(ctx, owner, out, query)
		}
		reply(w, status(err), out)
	case r.Method == "GET" || r.Method == "HEAD":
		v, err := st.workflowChange(ctx, ref, nil)
		reply(w, status(err), workflowViewOf(v))
	case id == "":
		var in workflowInput
		if !readV2Body(w, r, &in) {
			return
		}
		if in.Task != nil || in.Kind == "personal_task" {
			reply(w, 400, nil)
			return
		}
		in.Query = strings.TrimSpace(in.Query)
		v, err := s.newWorkflow(ctx, st, owner, in)
		var required *connectionRequired
		if errors.As(err, &required) {
			err = errInvalid
		}
		if err == nil {
			v, err = st.workflowCreate(ctx, workflowRef{owner, in.ID}, v)
		}
		reply(w, status(err), workflowViewOf(v))
	default:
		var in struct {
			Action string `json:"action"`
			Useful *bool  `json:"useful"`
		}
		if !readV2Body(w, r, &in) {
			return
		}
		if in.Action == "rate" && in.Useful == nil || in.Action != "rate" && in.Useful != nil {
			reply(w, 400, nil)
			return
		}
		ok := false
		v, err := st.workflowChange(ctx, ref, func(v *workflowState) bool {
			if in.Action == "rate" {
				if v.Run.Status == workflow.Completed {
					v.Useful = in.Useful
					ok = true
				}
			} else {
				ok = v.Run.Control(in.Action, time.Now())
				if ok && in.Action == "retry" {
					v.Connection = nil
				}
			}
			return ok
		})
		if err == nil && !ok {
			err = errConflict
		}
		reply(w, status(err), workflowViewOf(v))
	}
}
