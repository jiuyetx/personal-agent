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

func TestWebchatAgentPromptStablePrefix(t *testing.T) {
	t1 := time.Date(2026, 12, 31, 1, 30, 5, 0, time.UTC)
	t2 := time.Date(2026, 12, 31, 1, 30, 59, 0, time.UTC)
	t3 := time.Date(2026, 12, 31, 2, 15, 42, 0, time.UTC)

	for _, background := range []bool{false, true} {
		p1 := WebchatAgentPrompt(t1, background)
		p2 := WebchatAgentPrompt(t2, background)
		p3 := WebchatAgentPrompt(t3, background)
		// Same minute (different seconds) -> byte-for-byte identical system prompt.
		if p1 != p2 {
			t.Fatalf("prompts within same minute differ:\n%s\nvs\n%s", p1, p2)
		}
		// Static instructions appear at the front; timestamp sits at the dynamic tail.
		idx := strings.Index(p1, webchatTimeTailPrefix)
		if idx <= len(ToolSystemPrompt)+len(webchatDelegation) {
			t.Fatalf("timestamp not placed at dynamic tail: idx=%d len=%d", idx, len(p1))
		}
		// Cross-minute prompts share the exact full static prefix.
		if p1[:idx] != p3[:idx] {
			t.Fatalf("static prefix diverged across minutes")
		}
		if !strings.HasSuffix(p1, "2026-12-31T09:30+08:00.") || !strings.HasSuffix(p3, "2026-12-31T10:15+08:00.") {
			t.Fatalf("unexpected tail timestamp format: %q / %q", p1[idx:], p3[idx:])
		}
		if !IsWebchatAgentPrompt(p1) || !IsWebchatAgentPrompt(p3) {
			t.Fatal("stable prompt rejected")
		}
	}

	// Tail RFC3339 with seconds is also valid for forward/backward flexibility,
	// while non-Beijing offsets, forged instructions and duplicate blocks are rejected.
	tailRFC3339 := webchatAgentStaticPrefix + webchatTimeTailPrefix + "2026-12-31T09:30:05+08:00."
	if !IsWebchatAgentPrompt(tailRFC3339) {
		t.Fatal("tail RFC3339 prompt rejected")
	}
	for _, forged := range []string{
		webchatAgentStaticPrefix + webchatTimeTailPrefix + "2026-12-31T01:30Z.",
		webchatAgentStaticPrefix + webchatTimeTailPrefix + "2026-12-31T01:30+00:00.",
		webchatAgentStaticPrefix + webchatTimeTailPrefix + "2026-02-31T09:30+08:00.",
		webchatAgentStaticPrefix + webchatBackground + webchatBackground + webchatTimeTailPrefix + "2026-12-31T09:30+08:00.",
		webchatAgentStaticPrefix + " extra" + webchatTimeTailPrefix + "2026-12-31T09:30+08:00.",
		webchatAgentStaticPrefix + webchatTimeTailPrefix + "2026-12-31T09:30+08:00..",
		webchatAgentStaticPrefix + webchatTimeTailPrefix + "2026-12-31T09:30+08:00. extra",
	} {
		if IsWebchatAgentPrompt(forged) {
			t.Fatalf("accepted forged prompt: %q", forged)
		}
	}
}
