package webchat

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"personal-agent/internal/chat"
)

func syntheticToolCatalog(n int) []chat.Tool {
	names := []struct {
		name     string
		readOnly bool
		desc     string
	}{
		{"memory_search", true, "Search user memories"},
		{"conversation_search", true, "Search past chats"},
		{"memory_add", false, "Add memory"},
		{"memory_update", false, "Update memory"},
		{"memory_forget", false, "Forget memory"},
		{"google_accounts", true, "List Google accounts"},
		{"google_calendar", true, "Read Google Calendar"},
		{"calendar_free_slots", true, "Find free calendar slots"},
		{"calendar_propose", false, "Propose calendar event"},
		{"calendar_update_propose", false, "Propose calendar reschedule"},
		{"gmail_search", true, "Search Gmail"},
		{"gmail_read", true, "Read Gmail message"},
		{"gmail_digest", true, "Read Gmail digest"},
		{"gmail_send_propose", false, "Propose sending email"},
		{"device_events", true, "Read iOS events"},
		{"device_reminders", true, "Read iOS reminders"},
		{"ios_reminder_propose", false, "Propose iOS reminder"},
		{"schedule_list", true, "List schedules"},
		{"schedule_create", false, "Create schedule"},
		{"goal_list", true, "List goals"},
		{"web_search", true, "Search the web"},
		{"web_fetch", true, "Fetch web page"},
		{"weather_forecast", true, "Get weather forecast"},
		{"cn_calendar_info", true, "Get CN holiday info"},
		{"calc_eval", true, "Deterministic calculator"},
		{"mcp_notes_read", true, "Read MCP notes"},
	}
	var out []chat.Tool
	for i := 0; i < n; i++ {
		var name, desc string
		ro := true
		if i < len(names) {
			name = names[i].name
			desc = names[i].desc
			ro = names[i].readOnly
		} else {
			name = fmt.Sprintf("mcp_extra_%d", i)
			desc = fmt.Sprintf("Extra MCP tool %d", i)
		}
		out = append(out, chat.Tool{
			Name:        name,
			Description: desc,
			ReadOnly:    ro,
			Run:         func(context.Context, json.RawMessage) (string, error) { return "ok", nil },
		})
	}
	return out
}

func TestToolCascadeBoundsAndIntentSelection(t *testing.T) {
	// Even with 36 registered tools (above cmd/webchat-model maxTools=32),
	// cascade strictly mounts between 4 and 12 tools with tool_discover.
	all := syntheticToolCatalog(36)

	selected := cascadeSelectTools(all, cascadeInput{
		Question: "帮我查一下周末的日历空闲和天气",
	})
	if len(selected) < cascadeMinTools || len(selected) > cascadeMaxTools {
		t.Fatalf("selected count = %d, want [%d..%d]", len(selected), cascadeMinTools, cascadeMaxTools)
	}
	has := make(map[string]chat.Tool, len(selected))
	for _, tool := range selected {
		has[tool.Name] = tool
	}
	for _, want := range []string{"memory_search", "google_calendar", "device_events", "weather_forecast", "tool_discover"} {
		if _, ok := has[want]; !ok {
			t.Errorf("expected tool %q to be mounted", want)
		}
	}
	if toolFamilyOf("google_calendar_free_slots") != "calendar" ||
		toolFamilyOf("calendar_event") != "calendar" ||
		toolFamilyOf("device_events") != "calendar" ||
		toolFamilyOf("gmail_send") != "gmail" ||
		toolFamilyOf("gmail_modify") != "gmail" {
		t.Fatal("toolFamilyOf misaligned with production/T1.9 tool names")
	}

	// tool_discover can find unmounted tools (e.g. calc_eval).
	out, err := has["tool_discover"].Run(t.Context(), json.RawMessage(`{"query":"calc"}`))
	if err != nil {
		t.Fatalf("tool_discover error: %v", err)
	}
	if !strings.Contains(out, "calc_eval") {
		t.Fatalf("tool_discover output missing calc_eval: %q", out)
	}
}

func TestToolCascadeRecentStickinessAndPlanFamilies(t *testing.T) {
	all := syntheticToolCatalog(36)
	selected := cascadeSelectTools(all, cascadeInput{
		Question:     "好的继续",
		RecentTools:  []string{"gmail_search"},
		PlanFamilies: []string{"calc"},
	})
	if len(selected) < cascadeMinTools || len(selected) > cascadeMaxTools {
		t.Fatalf("selected count = %d, want [%d..%d]", len(selected), cascadeMinTools, cascadeMaxTools)
	}
	names := make(map[string]bool)
	for _, tool := range selected {
		names[tool.Name] = true
	}
	if !names["gmail_search"] {
		t.Error("expected recent sticky tool gmail_search to remain mounted")
	}
	if !names["calc_eval"] {
		t.Error("expected active plan family tool calc_eval to be mounted")
	}
	if !names["tool_discover"] {
		t.Error("expected tool_discover meta-tool to be mounted")
	}
}

func TestToolCascadeSmallCatalogAndEmptyInput(t *testing.T) {
	if got := cascadeSelectTools(nil, cascadeInput{Question: "hello"}); got != nil {
		t.Fatalf("expected nil for empty catalog, got %v", got)
	}
	small := syntheticToolCatalog(5)
	got := cascadeSelectTools(small, cascadeInput{Question: "hello"})
	if len(got) != 5 {
		t.Fatalf("small catalog should pass through unchanged, got %d", len(got))
	}
}
