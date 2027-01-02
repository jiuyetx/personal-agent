package webchat

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"personal-agent/internal/chat"
)

const (
	cascadeMinTools = 4
	cascadeMaxTools = 12
)

type cascadeInput struct {
	Question     string
	RecentTools  []string
	PlanFamilies []string
	MinTools     int
	MaxTools     int
}

var toolFamilyMap = map[string]string{
	// Core
	"memory_search":       "core",
	"conversation_search": "core",
	"tool_discover":       "core",
	// Memory mutations
	"memory_add":    "memory_write",
	"memory_update": "memory_write",
	"memory_forget": "memory_write",
	// Calendar (including iOS Apple Calendar device_events)
	"google_calendar":            "calendar",
	"google_calendar_free_slots": "calendar",
	"calendar_free_slots":        "calendar",
	"calendar_event":             "calendar",
	"calendar_propose":           "calendar",
	"calendar_update":            "calendar",
	"calendar_update_propose":    "calendar",
	"calendar_cancel":            "calendar",
	"calendar_cancel_propose":    "calendar",
	"device_events":              "calendar",
	// Gmail
	"gmail_search":          "gmail",
	"gmail_read":            "gmail",
	"gmail_digest":          "gmail",
	"gmail_send":            "gmail",
	"gmail_send_propose":    "gmail",
	"gmail_modify":          "gmail",
	"gmail_modify_propose":  "gmail",
	"gmail_attachment_read": "gmail",
	"google_accounts":       "google",
	// Device / iOS
	"device_reminders":     "device",
	"device_activity":      "device",
	"ios_reminder_propose": "device",
	// Schedule / Goals / Personal Tasks
	"schedule_list":      "schedule",
	"schedule_create":    "schedule",
	"goal_list":          "schedule",
	"goal_create":        "schedule",
	"personal_task_list": "schedule",
	// Open World (T1.7)
	"web_search":       "openworld",
	"web_fetch":        "openworld",
	"weather_forecast": "openworld",
	"cn_calendar_info": "openworld",
	// Calc (T3.2)
	"calc_eval": "calc",
	// Work / Knowledge
	"knowledge_search": "knowledge",
	"work_search":      "work",
	"work_result":      "work",
}

func toolFamilyOf(name string) string {
	if fam, ok := toolFamilyMap[name]; ok {
		return fam
	}
	if strings.HasPrefix(name, "mcp_") {
		return "mcp"
	}
	if strings.HasPrefix(name, "device_") {
		return "device"
	}
	if strings.HasPrefix(name, "gmail_") {
		return "gmail"
	}
	if strings.HasPrefix(name, "calendar_") || strings.HasPrefix(name, "google_calendar_") {
		return "calendar"
	}
	return "other"
}

var cascadeKeywordFamilies = []struct {
	family   string
	keywords []string
}{
	{"calendar", []string{"日程", "日历", "空闲", "空档", "改期", "取消会议", "会议", "约", "周末", "明天", "下周", "calendar", "schedule", "meeting", "free slot", "reschedule"}},
	{"gmail", []string{"邮件", "收件箱", "发信", "回信", "附件", "gmail", "email", "mail", "inbox", "reply"}},
	{"device", []string{"提醒事项", "系统提醒", "ios", "iphone", "步数", "活动", "reminder", "reminders", "device"}},
	{"schedule", []string{"定时", "提醒我", "每天", "每周", "目标", "任务", "goal", "recurring", "remind me"}},
	{"openworld", []string{"天气", "下雨", "晴天", "节假日", "调休", "放假", "搜索", "查一下", "网上", "网页", "链接", "http://", "https://", "weather", "holiday", "search", "web"}},
	{"memory_write", []string{"记住", "帮我记", "忘掉", "删除记忆", "更新记忆", "remember", "forget"}},
	{"calc", []string{"计算", "算一下", "汇率", "分摊", "税", "账单", "工作日", "calculate", "split bill", "tax"}},
	{"knowledge", []string{"文档", "上传的文件", "资料", "pdf", "knowledge", "document"}},
	{"work", []string{"简报", "后台任务", "上次查的", "brief", "report", "work"}},
}

// cascadeToolFamilies infers relevant tool families in O(1) from lexical hints.
func cascadeToolFamilies(question string) []string {
	lower := strings.ToLower(strings.TrimSpace(question))
	if lower == "" {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	add := func(f string) {
		if f != "" && !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	for _, entry := range cascadeKeywordFamilies {
		for _, kw := range entry.keywords {
			if strings.Contains(lower, kw) {
				add(entry.family)
				if entry.family == "calendar" || entry.family == "gmail" {
					add("google")
				}
				break
			}
		}
	}
	return out
}

var toolDiscoverSchema = json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"Keyword to search unmounted tools"},"family":{"type":"string","description":"Optional tool family (calendar, gmail, device, schedule, openworld, calc, mcp)"}},"additionalProperties":false}`)

type toolDiscoverArgs struct {
	Query  string `json:"query"`
	Family string `json:"family"`
}

// newToolDiscoverTool builds the read-only meta-tool that lets the model
// inspect unmounted capabilities without inflating the active tool schema.
func newToolDiscoverTool(all []chat.Tool, active map[string]bool) chat.Tool {
	catalog := make([]chat.Tool, 0, len(all))
	for _, t := range all {
		if t.Name == "tool_discover" || active[t.Name] {
			continue
		}
		catalog = append(catalog, t)
	}
	return chat.Tool{
		Name:        "tool_discover",
		Description: "Discover additional available tools that are not mounted in the current turn by keyword or family.",
		Parameters:  toolDiscoverSchema,
		ReadOnly:    true,
		Concurrent:  true,
		Run: toolArgs(func(_ context.Context, args toolDiscoverArgs) (string, error) {
			q := strings.ToLower(strings.TrimSpace(args.Query))
			fam := strings.ToLower(strings.TrimSpace(args.Family))
			var b strings.Builder
			count := 0
			for _, t := range catalog {
				tf := toolFamilyOf(t.Name)
				if fam != "" && tf != fam {
					continue
				}
				if q != "" && !strings.Contains(strings.ToLower(t.Name), q) &&
					!strings.Contains(strings.ToLower(t.Description), q) &&
					!strings.Contains(tf, q) {
					continue
				}
				fmt.Fprintf(&b, "- %s [%s]: %s\n", t.Name, tf, clipRunes(t.Description, 120))
				count++
				if count >= 12 {
					break
				}
			}
			if count == 0 {
				return "No additional matching tools found.", nil
			}
			return strings.TrimSuffix(b.String(), "\n"), nil
		}),
	}
}

// cascadeSelectTools dynamically mounts between minTools (default 4) and
// maxTools (default 12) tools per turn, keeping total schema well below the
// cmd/webchat-model maxTools=32 cap while preserving >=1 tool for round 0.
func cascadeSelectTools(all []chat.Tool, input cascadeInput) []chat.Tool {
	if len(all) == 0 {
		return nil
	}
	minT := input.MinTools
	if minT <= 0 {
		minT = cascadeMinTools
	}
	maxT := input.MaxTools
	if maxT <= 0 {
		maxT = cascadeMaxTools
	}
	if maxT < minT {
		maxT = minT
	}
	if len(all) <= maxT {
		out := make([]chat.Tool, len(all))
		copy(out, all)
		return out
	}

	wantedFamilies := make(map[string]bool)
	for _, f := range cascadeToolFamilies(input.Question) {
		wantedFamilies[f] = true
	}
	for _, f := range input.PlanFamilies {
		if f = strings.ToLower(strings.TrimSpace(f)); f != "" {
			wantedFamilies[f] = true
			if f == "calendar" || f == "gmail" {
				wantedFamilies["google"] = true
			}
		}
	}
	recentSet := make(map[string]bool, len(input.RecentTools))
	for _, name := range input.RecentTools {
		if name != "" {
			recentSet[name] = true
			wantedFamilies[toolFamilyOf(name)] = true
		}
	}

	// Reserve 1 slot for tool_discover so the model can discover hidden tools.
	budget := maxT - 1
	selected := make([]chat.Tool, 0, maxT)
	selectedNames := make(map[string]bool, maxT)
	addTool := func(t chat.Tool) bool {
		if len(selected) >= budget || selectedNames[t.Name] || t.Name == "tool_discover" {
			return false
		}
		selected = append(selected, t)
		selectedNames[t.Name] = true
		return true
	}

	// Tier 1: core read-only baseline.
	for _, t := range all {
		if toolFamilyOf(t.Name) == "core" {
			addTool(t)
		}
	}
	// Tier 2: recent sticky tools (last 2 turns).
	for _, t := range all {
		if recentSet[t.Name] {
			addTool(t)
		}
	}
	// Tier 3: matched intent & active plan families (read-only first, then writes).
	for _, t := range all {
		if t.ReadOnly && wantedFamilies[toolFamilyOf(t.Name)] {
			addTool(t)
		}
	}
	for _, t := range all {
		if !t.ReadOnly && wantedFamilies[toolFamilyOf(t.Name)] {
			addTool(t)
		}
	}
	// Tier 4: backfill read-only tools, then any remaining, up to minT-1 (plus tool_discover = minT).
	minBeforeDiscover := minT - 1
	if len(selected) < minBeforeDiscover {
		for _, t := range all {
			if t.ReadOnly && len(selected) < minBeforeDiscover {
				addTool(t)
			}
		}
	}
	if len(selected) < minBeforeDiscover {
		for _, t := range all {
			if len(selected) < minBeforeDiscover {
				addTool(t)
			}
		}
	}

	selected = append(selected, newToolDiscoverTool(all, selectedNames))
	return selected
}
