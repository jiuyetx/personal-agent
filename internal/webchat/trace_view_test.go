package webchat

import (
	"strings"
	"testing"
	"time"

	"personal-agent/internal/policy"
)

func TestTraceViewerShowsTaskFailureAfterCompensation(t *testing.T) {
	tr := trace{ID: randomID(), Start: time.Now(), Status: 200, Action: "retry", TaskStatus: "failed"}
	if tr.decide(t.Context(), 42, checklistTool, policy.Ask, true) != policy.Allow {
		t.Fatal("expected approved operation")
	}
	if _, ok := executeTask(t.Context(), &tr, 42, task{Tool: checklistTool, Attempts: 2}, []turn{{Revision: 1, Question: "private-text", Answer: "no list"}}); ok {
		t.Fatal("expected empty checklist to fail validation")
	}
	tr.Duration = time.Since(tr.Start).Microseconds()
	var view strings.Builder
	if err := tracePage.Execute(&view, []trace{tr}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"HTTP 200", "任务 failed", "策略决策", "approved", "任务执行记录", "retry", "task.verify", "no_data", "compensated"} {
		if !strings.Contains(view.String(), want) {
			t.Fatalf("viewer omitted %q", want)
		}
	}
	if strings.Contains(view.String(), "private-text") || strings.Contains(view.String(), "no list") {
		t.Fatal("private payload in trace")
	}
}
