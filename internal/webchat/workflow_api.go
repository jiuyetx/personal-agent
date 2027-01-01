package webchat

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"personal-agent/internal/workflow"
)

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

func (s *server) workflowsAPI(ctx context.Context, st *store, owner int64, r *http.Request) (any, error) {
	id := r.PathValue("id")
	if id != "" && !validID.MatchString(id) {
		return nil, errMissing
	}
	ref := workflowRef{owner, id}
	switch {
	case r.URL.Path == "/v1/workflow-metrics":
		return st.workflowMetrics(ctx, owner)
	case (r.Method == "GET" || r.Method == "HEAD") && id == "":
		query := strings.TrimSpace(r.URL.Query().Get("q"))
		if len(query) > 240 {
			return nil, errInvalid
		}
		return st.workflowSearch(ctx, owner, query)
	case r.Method == "GET" || r.Method == "HEAD":
		v, err := st.workflowChange(ctx, ref, nil)
		return workflowViewOf(v), err
	case id == "":
		var in workflowInput
		if !decodeBody(r, &in) {
			return nil, errInvalid
		}
		if in.Task != nil || in.Kind == "personal_task" {
			return nil, errInvalid
		}
		in.Query = strings.TrimSpace(in.Query)
		v, err := s.newWorkflow(ctx, st, owner, in)
		var required *connectionRequired
		if errors.As(err, &required) {
			err = errInvalid
		}
		if err == nil {
			v, err = st.workflowCreate(ctx, workflowRef{owner, in.ID}, v)
			if err == nil && v.Run.Due(time.Now()) {
				s.wakeWorkflowWorker()
			}
		}
		return workflowViewOf(v), err
	default:
		var in struct {
			Action string `json:"action"`
			Useful *bool  `json:"useful"`
		}
		if !decodeBody(r, &in) {
			return nil, errInvalid
		}
		if in.Action == "rate" && in.Useful == nil || in.Action != "rate" && in.Useful != nil {
			return nil, errInvalid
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
		} else if err == nil && v.Run.Due(time.Now()) {
			s.wakeWorkflowWorker()
		}
		return workflowViewOf(v), err
	}
}
