// Package episode projects existing private records into a read-only timeline.
// It never invokes a model, resolves a file name or dispatches a tool.
package episode

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"personal-agent/internal/memory"
)

var china = time.FixedZone("CST", 8*3600)

const Help = `/episodes [今天|昨天|本周|上周|日期] [关键词…] 回顾当前项目
/resume [编号或关键词] 接着上次做，可加 | 本次要求 续写对话`

type Query struct {
	Resume               bool
	TasksOnly, ChatsOnly bool
	Words                []string
	From, Until          time.Time
	ID, Prompt           string
}

var datePattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
var refPattern = regexp.MustCompile(`^(c[1-9][0-9]{0,18}-[a-f0-9]{10}|p[a-f0-9]{12}|w[a-f0-9]{20})$`)
var topicRecall = regexp.MustCompile(`^(上次|最近|今天|昨天|前天|本周|这周|上周)(?:我们|我)?(?:的)?(.{1,64}?)(?:做到哪了|做到哪里了|聊到哪了|进展如何了?)$`)
var recall = regexp.MustCompile(`^(?:我|我们)?(上次|最近|今天|昨天|前天|本周|这周|上周)(?:我们|我)?(?:做了什么|做过什么|做了哪些事|做到哪了|做到哪里了|做到了哪里|做过哪些事|聊了什么|聊到哪了|干了什么)$`)

// Command deliberately limits natural language matches to requests for recall.
// A regular message that mentions an earlier conversation remains a normal turn.
func Command(line string) (string, bool) {
	s := strings.TrimSpace(line)
	fields := strings.Fields(s)
	if len(fields) > 0 && (fields[0] == "/episodes" || fields[0] == "/resume") {
		return s, true
	}
	s = strings.TrimRight(strings.TrimPrefix(s, "/agent "), "？?。！!")
	if m := recall.FindStringSubmatch(s); m != nil {
		cmd := "/episodes"
		if m[1] != "最近" && m[1] != "上次" {
			cmd += " " + m[1]
		}
		if strings.Contains(s, "聊") {
			cmd += " 对话"
		}
		return cmd, true
	}
	if m := topicRecall.FindStringSubmatch(s); m != nil {
		date := m[1] + " "
		if m[1] == "上次" || m[1] == "最近" {
			date = ""
		}
		return "/episodes " + date + m[2], true
	}
	switch s {
	case "继续上次的任务", "接着上次的任务":
		return "/resume 任务", true
	case "接着上次聊", "继续上次的对话":
		return "/resume 对话", true
	case "接着做", "接着上次做", "继续上次", "从上次继续", "继续上次做的事":
		return "/resume", true
	}
	for _, prefix := range []string{"继续上次的", "接着上次的", "回顾上次的"} {
		if rest, ok := strings.CutPrefix(s, prefix); ok && rest != "" {
			if prefix == "回顾上次的" {
				return "/episodes " + rest, true
			}
			return "/resume " + rest, true
		}
	}
	return "", false
}

func Parse(cmd string, now time.Time) (Query, error) {
	left, prompt, split := strings.Cut(cmd, "|")
	fields := strings.Fields(left)
	if len(fields) == 0 || fields[0] != "/resume" && fields[0] != "/episodes" {
		return Query{}, fmt.Errorf("请使用 /episodes 或 /resume")
	}
	q := Query{Resume: fields[0] == "/resume", Prompt: strings.TrimSpace(prompt)}
	if split && (!q.Resume || !Safe(q.Prompt) || utf8.RuneCountInString(q.Prompt) > 1200) {
		return Query{}, fmt.Errorf("续写要求请用 /resume 编号 | 要求，限 1200 字且不含敏感内容")
	}
	args := fields[1:]
	if len(args) > 0 {
		day := now.In(china)
		day = time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, china)
		start, days := day, 1
		switch args[0] {
		case "今天":
		case "昨天":
			start = start.AddDate(0, 0, -1)
		case "前天":
			start = start.AddDate(0, 0, -2)
		case "上周", "这周", "本周":
			start = start.AddDate(0, 0, -(int(day.Weekday())+6)%7)
			if args[0] == "上周" {
				start = start.AddDate(0, 0, -7)
			}
			days = 7
		default:
			if datePattern.MatchString(args[0]) {
				var err error
				start, err = time.ParseInLocation(time.DateOnly, args[0], china)
				if err != nil {
					return Query{}, fmt.Errorf("日期无效，请使用 YYYY-MM-DD")
				}
			} else {
				days = 0
			}
		}
		if days > 0 {
			q.From, q.Until = start, start.AddDate(0, 0, days)
			args = args[1:]
		}
	}
	if len(args) > 0 && (args[0] == "任务" || args[0] == "对话") {
		q.TasksOnly = args[0] == "任务"
		q.ChatsOnly = !q.TasksOnly
		args = args[1:]
	}
	if len(args) == 1 && refPattern.MatchString(args[0]) {
		q.ID = args[0]
	} else {
		if len(args) > 8 || len(args) > 0 && (!Safe(strings.Join(args, " ")) || utf8.RuneCountInString(strings.Join(args, " ")) > 128) {
			return Query{}, fmt.Errorf("查询限 8 个词、128 字，请勿输入敏感信息")
		}
		q.Words = args
	}
	return q, nil
}

func Safe(s string) bool {
	return memory.AllowSummary(s) && !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.Is(unicode.Bidi_Control, r) || unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
	})
}

type Entry struct {
	ID, Kind, Title, Progress, Next, Action string
	Closed                                  bool
	At                                      time.Time
}

func (q Query) InRange(t time.Time) bool {
	return !t.IsZero() && (q.From.IsZero() || !t.Before(q.From) && t.Before(q.Until))
}

func (q Query) Match(e Entry) bool {
	if q.ID != "" && q.ID != e.ID || !q.InRange(e.At) {
		return false
	}
	chat := strings.HasPrefix(e.ID, "c")
	if q.TasksOnly && chat || q.ChatsOnly && !chat {
		return false
	}
	text := strings.ToLower(strings.Join([]string{e.Title, e.Progress, e.Next}, " "))
	if !Safe(text) {
		return false
	}
	for _, w := range q.Words {
		if !strings.Contains(text, strings.ToLower(w)) {
			return false
		}
	}
	return true
}

func Clip(text string, n int) string {
	r := []rune(strings.Join(strings.Fields(text), " "))
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return string(r)
}

func (e Entry) Display(detail bool) string {
	n := 80
	if detail {
		n = 420
	}
	s := fmt.Sprintf("[%s] %s · %s · %s\n%s", e.ID, e.At.In(china).Format("2006-01-02 15:04"), e.Kind, Clip(e.Title, 80), Clip(e.Progress, n))
	if e.Next != "" {
		s += "\n" + Clip(e.Next, 240)
		if e.Action != "" {
			s += " " + e.Action
		}
	}
	return s
}

// Resolve returns a chat reference only for an unambiguous continuation.
// A plan or workflow can only return information and its normal command.
func (q Query) Resolve(items []Entry) (string, string) {
	slices.SortStableFunc(items, func(a, b Entry) int { return b.At.Compare(a.At) })
	if len(items) == 0 {
		return "当前项目没有匹配的可回顾记录。可用 /episodes 查看最近记录。", ""
	}
	if q.Resume && (len(items) == 1 || len(q.Words) == 0 && q.From.IsZero()) {
		e := items[0]
		if q.ID == "" && len(q.Words) == 0 && q.From.IsZero() && e.Closed {
			for _, item := range items {
				if !item.Closed && !strings.HasPrefix(item.ID, "c") {
					e = item
					break
				}
			}
		}
		if strings.HasPrefix(e.ID, "c") {
			return "", e.ID
		}
		msg := e.Display(true)
		if q.Prompt != "" {
			msg += "\n续写要求仅适用于对话。任务状态未改变。"
		}
		return msg, ""
	}
	var lines []string
	if q.Resume {
		lines = append(lines, "找到多条记录，请用 /resume 编号 选择一条。")
	} else {
		lines = append(lines, "最近记录（北京时间） · /resume 编号 继续")
	}
	for _, e := range items[:min(len(items), 5)] {
		lines = append(lines, e.Display(q.ID != ""))
	}
	return strings.Join(lines, "\n\n"), ""
}
