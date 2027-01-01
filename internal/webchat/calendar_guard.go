package webchat

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"personal-agent/internal/chat"
)

const (
	calendarTime             = `(?:(上午|下午|凌晨|晚上)[ \x{202f}]?)?\b([01]?[0-9]|2[0-3])[:：]([0-5][0-9])(?:[ \x{202f}]?([ap]m))?\b`
	calendarKeyword          = `(?:会议|开会|例会|日程|日历|行程|安排|预约|约见|面试|\b(?:meet(?:ings?)?|calls?|appointments?|calendar|schedule[ds]?|events?)\b)`
	calendarRetryInstruction = "请用可用的日历工具（google_calendar 或 device_events）核实具体日程。引用查询返回的原始标题与时间，并注明来自 Google 日历或 iPhone 日历。没有工具、查询失败或没有结果时，请说明无法核实，省略未核实的日程，不要猜测原因。不要重复执行其他操作。\n\n"
	calendarDisclaimer       = "\n\n注：以上日程内容未经日历工具核实，可能不准确。"
	calendarUnverified       = "本轮未能核实这项日程，无法确认它是否存在或来自哪个日历。"
)

var (
	// Match either order, including a heading followed by a list or time range.
	calendarClaim          = regexp.MustCompile(`(?is)(?:` + calendarTime + `.{0,40}` + calendarKeyword + `|` + calendarKeyword + `.{0,40}` + calendarTime + `)`)
	calendarClock          = regexp.MustCompile(`(?i)` + calendarTime)
	calendarTopic          = regexp.MustCompile(`(?i)` + calendarKeyword)
	pastQuestion           = regexp.MustCompile(`(?i)昨天|昨日|前天|上周|上星期|上个月|之前|历史|上次|过去|\b(?:yesterday|last\s+(?:week|month|year)|previous(?:ly)?|history)\b`)
	currentPeriod          = regexp.MustCompile(`(?i)今日|今[天晚]|明[日天晚]|本[周月]|下[周月]|接下来|未来|\b(?:today|tonight|tomorrow|upcoming|next)\b`)
	calendarQuestion       = regexp.MustCompile(`(?i)今[日天]简报|每日简报|日历|日程|行程|会议|开会|幽灵事件|\b(?:briefing|calendar|agenda|meetings?)\b`)
	calendarRiskQuestion   = regexp.MustCompile(`(?i)简报|日程|日历|行程|会议|开会|例会|安排|预约|约见|面试|幽灵事件|\b(?:briefing|calendar|agenda|meetings?|schedules?|appointments?)\b`)
	calendarPartialClock   = regexp.MustCompile(`[0-9][:：]`)
	calendarLookupClaim    = regexp.MustCompile(`(?i)(?:经查询|我查[了到]|查询结果|来自\s*(?:iPhone|Google)|根据).{0,30}(?:日历|calendar|device_events)|(?:iPhone\s*|Google\s*)?(?:日历|calendar).{0,15}(?:无相关记录|没有记录|没有找到|查到|显示|shows|found)`)
	toolDraftPreamble      = regexp.MustCompile(`(?i)(?:先帮你|先为你|让我先|我先|马上为你|马上帮|请稍候|稍候片刻|稍等片刻|请稍等|正在查|正在检索|正在搜索|正在读取|正在获取|查一下|查询一下|检索一下|搜一下|搜索一下|查找一下|看一下|查看一下|翻一下|读取一下|获取一下|核实一下|确认一下|调用工具|let me (?:check|search|look|read|fetch|query|verify|pull)|i(?:'ll| will) (?:check|search|look|read|fetch|query|verify)|please (?:wait|hold)|one moment|just a moment)`)
	scheduleDenialHazardRe = regexp.MustCompile(`(?i)(?:不能|无法|没法|不支持|缺乏|没有权限|没有.{0,12}自动|手动|cannot|can't|unable|lack permission|don't have the ability)`)
)

func isPastCalendarQuestion(question string) bool {
	return pastQuestion.MatchString(question) && !currentPeriod.MatchString(question)
}

// hasCalendarStreamRisk reports whether the question carries schedule/briefing,
// current/upcoming, or past-tense time intent that must be fully buffered before
// running calendar_guard so retry semantics never degrade.
func hasCalendarStreamRisk(question string) bool {
	return calendarQuestion.MatchString(question) || calendarRiskQuestion.MatchString(question) ||
		currentPeriod.MatchString(question) || isPastCalendarQuestion(question)
}

// isCalendarSectionHeading reports whether a complete line starts a calendar
// topic section (matching needsCalendarCheck's heading detection).
func isCalendarSectionHeading(line string) bool {
	line = strings.TrimSpace(line)
	if line == "" || len(calendarClocks(line)) > 0 {
		return false
	}
	if strings.HasPrefix(line, "#") || strings.HasSuffix(strings.TrimRight(line, "*_"), ":") ||
		strings.HasSuffix(strings.TrimRight(line, "*_"), "：") {
		return calendarTopic.MatchString(line)
	}
	return false
}

// looksLikeToolDraft detects transition/narration text that models sometimes
// emit before invoking tool_calls (regardless of length, e.g. 10-100+ runes).
func looksLikeToolDraft(s string) bool {
	return toolDraftPreamble.MatchString(s)
}

// hasCalendarTextHazard reports whether a buffered text fragment may form an
// unverified calendar claim (clock time, partial clock, calendar topic, or
// lookup attribution) and therefore must be held until a full line is verified.
func hasCalendarTextHazard(s string) bool {
	return calendarClock.MatchString(s) || calendarPartialClock.MatchString(s) ||
		calendarTopic.MatchString(s) || calendarLookupClaim.MatchString(s)
}

func hasScheduleDenialHazard(s string) bool {
	return scheduleDenialHazardRe.MatchString(s)
}

func scheduleIntentQuestion(question string) bool {
	return containsAny(strings.ToLower(question),
		"提醒", "定时", "每天", "每周", "工作日", "周期", "主动", "后台", "自动",
		"关闭", "离线", "发消息", "推送", "通知", "监控", "巡检",
		"remind", "schedule", "cron", "automated", "background", "proactive",
		"notify", "push", "offline", "auto")
}

type calendarEventEvidence struct {
	title  string
	clocks []string
}

func calendarEvidence(results []chat.ToolResult) []calendarEventEvidence {
	var events []calendarEventEvidence
	for _, r := range results {
		if r.Failed {
			continue
		}
		header, rows, _ := strings.Cut(r.Output, "\n")
		switch r.Call.Name {
		case "google_calendar":
			if header != "Google Calendar events:" {
				continue
			}
		case "device_events":
			if header != "iPhone calendar, next seven days:" {
				continue
			}
		default:
			continue
		}
		for row := range strings.SplitSeq(rows, "\n") {
			if !strings.HasPrefix(row, "- ") {
				continue
			}
			row = strings.TrimPrefix(row, "- ")
			when, title, _ := strings.Cut(row, " | ")
			if r.Call.Name == "google_calendar" {
				title, _, _ = strings.Cut(title, " @ ")
			} else if m := calendarClock.FindStringIndex(row); m != nil {
				// Older iOS clients place the localized time before the title.
				when, title = row[:m[1]], row[m[1]:]
				if detail := strings.LastIndex(title, " ("); detail >= 0 {
					title = title[:detail]
				}
			}
			title = strings.ToLower(strings.TrimSpace(title))
			if clocks := calendarClocks(when); len(clocks) > 0 && title != "" {
				events = append(events, calendarEventEvidence{title: title, clocks: clocks})
			}
		}
	}
	return events
}

func calendarClocks(s string) []string {
	var times []string
	for _, m := range calendarClock.FindAllStringSubmatch(s, -1) {
		hour, _ := strconv.Atoi(m[2])
		if hour <= 12 {
			switch strings.ToLower(m[1] + m[4]) {
			case "am", "上午", "凌晨":
				hour %= 12
			case "pm", "下午", "晚上":
				hour = hour%12 + 12
			}
		}
		times = append(times, fmt.Sprintf("%02d:%s", hour, m[3]))
	}
	return times
}

func needsCalendarCheck(question, answer string, evidence []calendarEventEvidence) bool {
	if pastQuestion.MatchString(question) && !currentPeriod.MatchString(question) && !currentPeriod.MatchString(answer) {
		return false
	}
	section := false
	for line := range strings.SplitSeq(answer, "\n") {
		line = strings.TrimSpace(line)
		clocks := calendarClocks(line)
		if len(clocks) == 0 {
			if strings.HasPrefix(line, "#") || strings.HasSuffix(strings.TrimRight(line, "*_"), ":") ||
				strings.HasSuffix(strings.TrimRight(line, "*_"), "：") {
				section = calendarTopic.MatchString(line)
			}
			continue
		}
		if !section && !calendarClaim.MatchString(line) {
			continue
		}
		lower := strings.ToLower(line)
		if !slices.ContainsFunc(evidence, func(event calendarEventEvidence) bool {
			return strings.Contains(lower, event.title) && !slices.ContainsFunc(clocks, func(clock string) bool {
				return !slices.Contains(event.clocks, clock)
			})
		}) {
			return true
		}
	}
	return false
}

func unverifiedCalendarAnswer(question, answer string, results []chat.ToolResult) bool {
	evidence := calendarEvidence(results)
	if needsCalendarCheck(question, answer, evidence) {
		return true
	}
	if !calendarQuestion.MatchString(question) {
		return false
	}
	var google, iphone bool
	for _, r := range results {
		if r.Failed {
			continue
		}
		switch r.Call.Name {
		case "google_calendar":
			google = google || strings.HasPrefix(r.Output, "Google Calendar events:\n") || r.Output == "No events in that range."
		case "device_events":
			iphone = iphone || strings.HasPrefix(r.Output, "iPhone calendar, next seven days:\n") || r.Output == "iPhone calendar: no events in the next seven days."
		}
	}
	for _, claim := range calendarLookupClaim.FindAllString(strings.ToLower(answer), -1) {
		sourceGoogle := strings.Contains(claim, "google")
		sourceDevice := strings.Contains(claim, "iphone") || strings.Contains(claim, "device_events")
		if sourceGoogle && !google || sourceDevice && !iphone || !google && !iphone {
			return true
		}
	}
	return false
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
