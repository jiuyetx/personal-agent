package webchat

import (
	"regexp"
	"strings"

	"personal-agent/internal/chat"
)

const (
	calendarTime             = `\b(?:[01]?[0-9]|2[0-3])[:：][0-5][0-9](?:[ap]m)?\b`
	calendarKeyword          = `(?:会议|开会|例会|日程|日历|行程|安排|预约|约见|面试|\b(?:meet(?:ings?)?|calls?|appointments?|calendar|schedule[ds]?|events?)\b)`
	calendarRetryInstruction = "请先调用可用的日历工具（google_calendar 或 device_events）核实具体日程。只引用本次查询返回的事件；没有工具、查询失败或没有结果时，请明确回答“未查询到日历数据”，不要猜测日程或原因。不要重复执行其他操作。\n\n"
	calendarDisclaimer       = "\n\n注：以上日程内容未经日历工具核实，可能不准确。"
)

var (
	// Match either order, including a heading followed by a list or time range.
	calendarClaim = regexp.MustCompile(`(?is)(?:` + calendarTime + `.{0,40}` + calendarKeyword + `|` + calendarKeyword + `.{0,40}` + calendarTime + `)`)
	pastQuestion  = regexp.MustCompile(`(?i)昨天|昨日|前天|上周|上星期|上个月|之前|历史|上次|过去|\b(?:yesterday|last\s+(?:week|month|year)|previous(?:ly)?|history)\b`)
)

// ToolRequest.Results includes rejected calls and is cumulative within one
// Agent.Reply. Keep evidence across rounds, never just model-requested names.
type toolEvidence map[string]bool

func (used toolEvidence) record(results []chat.ToolResult) {
	for _, r := range results {
		out := strings.TrimSpace(r.Output)
		if r.Failed || out == "" || out == "[tool result budget exhausted]" {
			continue
		}
		// Empty agendas and iOS permission failures are reported as text.
		switch r.Call.Name {
		case "google_calendar":
			if out == "No events in that range." {
				continue
			}
		case "device_events":
			if strings.HasPrefix(out, "Device data unavailable:") || strings.HasPrefix(out, "error:") ||
				strings.HasPrefix(out, "iPhone calendar: no events") {
				continue
			}
		}
		used[r.Call.Name] = true
	}
}

func needsCalendarCheck(question, answer string, used toolEvidence) bool {
	return !used["google_calendar"] && !used["device_events"] &&
		calendarClaim.MatchString(answer) && !pastQuestion.MatchString(question)
}

func calendarRetryMessages(base []message, results []chat.ToolResult) []message {
	question := base[len(base)-1].Content
	if len(calendarRetryInstruction)+len(question) > 8192 {
		// The relay limits each user message to 8192 bytes. Preserve all of
		// the user's question, including any constraints at the end.
		base[len(base)-1].Content = calendarRetryInstruction
		base = append(base, message{Role: "user", Content: question})
	} else {
		base[len(base)-1].Content = calendarRetryInstruction + question
	}
	return append(base, toolMessages(results)...)
}
