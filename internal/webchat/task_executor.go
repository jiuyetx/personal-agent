package webchat

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"personal-agent/internal/workflow"
)

// Extract list items literally. Conversation text is never interpreted as an
// instruction to run another tool or forwarded to a personal account.
var listItem = regexp.MustCompile(`^(?:[-*+]\s+|[0-9]+[.)、]\s*)(?:\[([ xX])\]\s*)?(.+)$`)

func renderTask(tool string, turns []turn) []byte {
	var b bytes.Buffer
	for _, v := range turns {
		switch tool {
		case exportTool:
			fmt.Fprintf(&b, "## 第 %d 轮\n\n### 提问\n\n%s\n\n### 回答\n\n%s\n\n", v.Revision, v.Question, v.Answer)
		case checklistTool:
			var fence string
			for line := range strings.Lines(v.Answer) {
				line = strings.TrimSpace(line)
				if fence != "" {
					if strings.HasPrefix(line, fence) && strings.Trim(line, fence[:1]) == "" {
						fence = ""
					}
					continue
				}
				if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
					fence = line[:len(line)-len(strings.TrimLeft(line, line[:1]))]
					continue
				}
				// Do not reopen completed checkboxes or treat code as tasks.
				if parts := listItem.FindStringSubmatch(line); parts != nil && strings.TrimSpace(parts[1]) == "" {
					fmt.Fprintf(&b, "- [ ] %s\n", parts[2])
				}
			}
		}
	}
	return b.Bytes()
}

// Both steps are bounded local transforms. The caller holds the grant and
// conversation revision locks and commits the encrypted result and approval
// together. No remote handler or irreversible write may run in this scope.
func executeTask(ctx context.Context, t *trace, owner int64, x task, turns []turn) (string, bool) {
	if x.Tool != exportTool && x.Tool != checklistTool {
		return "", false
	}
	var draft []byte
	render := func(context.Context, workflow.Job) workflow.Result {
		draft = renderTask(x.Tool, turns)
		return workflow.Result{Code: workflow.Success}
	}
	discard := func(context.Context, workflow.Job) workflow.Result {
		clear(draft)
		draft = nil
		return workflow.Result{Code: workflow.Success}
	}
	verify := func(context.Context, workflow.Job) workflow.Result {
		if len(draft) == 0 {
			return workflow.Result{Code: workflow.NoData}
		}
		if len(draft) > 256<<10 {
			return workflow.Result{Code: workflow.Invalid}
		}
		return workflow.Result{Code: workflow.Success}
	}
	e := workflow.NewExecutor()
	if e.Register(x.Tool, "render", render, discard) != nil || e.Register(x.Tool, "verify", verify, nil) != nil {
		return "", false
	}
	now := time.Now()
	run, err := e.New(workflow.Scope{Owner: strconv.FormatInt(owner, 10)}, x.Tool, "", []workflow.Spec{{Name: "render"}, {Name: "verify", Needs: []int{0}}}, now, now.Add(5*time.Second))
	if err != nil {
		return "", false
	}
	if x.Attempts > 1 {
		t.Events = append(t.Events, workflow.Event{Seq: 1, At: now, Kind: "retry", Attempt: x.Attempts})
	}
	for run.Due(time.Now()) && ctx.Err() == nil {
		claim, ok := run.Claim(time.Now())
		if !ok {
			break
		}
		name := "task." + run.Steps[claim.Step].Name
		if run.Status == workflow.Compensating {
			name = "task.compensate"
		}
		_ = t.step(name, func() error {
			res := e.Execute(ctx, run, claim)
			if !run.Finish(claim, res, time.Now()) || res.Code != workflow.Success {
				return errInvalid
			}
			return nil
		})
	}
	for _, event := range run.Events {
		event.Seq = uint64(len(t.Events) + 1)
		t.Events = append(t.Events, event)
	}
	if run.Status != workflow.Completed {
		clear(draft)
		return "", false
	}
	return string(draft), true
}
