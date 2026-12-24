package orchestrator

import (
	"context"
	"encoding/json"
	"io"
	"strings"

	"personal-agent/internal/chat"
)

type ModelPlanner struct{ Model chat.Model }

// No note text, original answers, or scope identifiers enter this prompt.
// Outputs are validated against the allowed cards by Engine.Run.
func (p ModelPlanner) Plan(ctx context.Context, in PlannerInput) ([]Step, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	text, err := p.Model.Complete(ctx, chat.Request{Stage: "coach", Question: string(raw)})
	if err != nil {
		return nil, err
	}
	var response struct {
		Steps []Step `json:"steps"`
	}
	d := json.NewDecoder(strings.NewReader(text))
	d.DisallowUnknownFields()
	if err := d.Decode(&response); err != nil {
		return nil, nil
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return nil, nil
	}
	return response.Steps, nil
}
