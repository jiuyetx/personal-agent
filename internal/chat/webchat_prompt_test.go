package chat

import (
	"strings"
	"testing"
	"time"
)

func TestWebchatAgentPromptCalendarCompatibility(t *testing.T) {
	now := time.Date(2026, 12, 31, 1, 30, 0, 0, time.UTC)
	legacy := ToolSystemPrompt + "\nCurrent Beijing time: 2026-12-31T09:30:00+08:00.\n" +
		"Use tools for explicit delegations. Ask only for essential missing scope or time. Interpret schedules in Asia/Shanghai, explain the next run in plain language, and never claim a task or write succeeded without its tool receipt. A connected account permits access for the requested job; recurring monitoring requires an explicit request. External writes are proposals for user review."
	for _, background := range []bool{false, true} {
		prompt := WebchatAgentPrompt(now, background)
		if !strings.Contains(prompt, "only from calendar tool results returned in this run") {
			t.Fatal("missing calendar verification instruction")
		}
		suffix := ""
		if background {
			suffix = webchatBackground
		}
		for _, valid := range []string{prompt, legacy + suffix, legacy + webchatPersonalization + suffix} {
			if !IsWebchatAgentPrompt(valid) || IsWebchatAgentPrompt(valid+" extra instruction") {
				t.Fatalf("incorrect relay acceptance for %q", valid)
			}
		}
	}
}
