package wechat

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var clockRE = regexp.MustCompile(`^(今天|明天|后天|每天)?(早上|上午|中午|下午|晚上|凌晨)?([0-9零一二两三四五六七八九十]{1,3})(?:点|时|:|：)(半|[0-9零一二三四五六七八九十]{1,3}分?)?\s*提醒我[，, ]*(.+)$`)
var intervalRE = regexp.MustCompile(`^([0-9零一二两三四五六七八九十]{1,3}|半)(秒|分钟|小时|天)后提醒我[，, ]*(.+)$`)

func number(s string) int {
	if n, e := strconv.Atoi(s); e == nil {
		return n
	}
	s = strings.ReplaceAll(s, "两", "二")
	digit := func(v string) int {
		if len([]rune(v)) != 1 {
			return -1
		}
		return strings.Index("零一二三四五六七八九", v) / 3
	}
	if a, b, ok := strings.Cut(s, "十"); ok {
		x, y := 1, 0
		if a != "" {
			x = digit(a)
		}
		if b != "" {
			y = digit(b)
		}
		if x < 1 || y < 0 {
			return -1
		}
		return x*10 + y
	}
	return digit(s)
}
func natural(line string, now time.Time) (string, bool) {
	line = strings.TrimPrefix(line, "请")
	if p := intervalRE.FindStringSubmatch(line); p != nil {
		n := number(p[1])
		if p[1] == "半" && p[2] == "小时" {
			n = 30
			p[2] = "分钟"
		}
		if n <= 0 {
			return "/remind invalid 时间无效", true
		}
		d := time.Duration(n) * map[string]time.Duration{"分钟": time.Minute, "秒": time.Second, "小时": time.Hour, "天": 24 * time.Hour}[p[2]]
		return "/remind " + d.String() + " " + p[3], true
	}
	p := clockRE.FindStringSubmatch(line)
	if p == nil {
		return "", false
	}
	h, m := number(p[3]), 0
	if p[4] == "半" {
		m = 30
	} else if p[4] != "" {
		m = number(strings.TrimSuffix(p[4], "分"))
	}
	if h < 0 || h > 23 || m < 0 || m > 59 {
		return "/daily invalid 时间无效", true
	}
	switch p[2] {
	case "下午", "晚上":
		if h < 12 {
			h += 12
		}
	case "中午":
		if h <= 3 {
			h += 12
		}
	case "凌晨", "上午":
		if h == 12 {
			h = 0
		}
	}
	if p[1] == "每天" {
		return fmt.Sprintf("/daily %02d:%02d %s", h, m, p[5]), true
	}
	now = now.In(china)
	at := time.Date(now.Year(), now.Month(), now.Day()+map[string]int{"明天": 1, "后天": 2}[p[1]], h, m, 0, 0, china)
	if !at.After(now) && p[1] == "" {
		at = at.AddDate(0, 0, 1)
	}
	return "/remind " + at.Sub(now).String() + " " + p[5], true
}

var moveRE = regexp.MustCompile(`^(?:请)?把提醒\s*#?([1-9][0-9]{0,8})\s*改到\s*(今天|明天|后天|[0-9]{4}-[0-9]{2}-[0-9]{2})\s*([0-9]{2}:[0-9]{2})[。]?$`)

var cancelRE = regexp.MustCompile(`^取消提醒\s*#?([1-9][0-9]{0,8})[。]?$`)

// Only the authenticated user's original text may mutate the reminder list.
// Run here on the state owner, never in the model worker or on generated text.
func reminderTool(line string, now time.Time) (string, bool) {
	q := strings.TrimSpace(strings.TrimPrefix(line, "/agent "))
	switch strings.TrimRight(q, "？?。") {
	case "查看提醒", "我的提醒", "提醒列表", "我有哪些提醒", "列出提醒":
		return "/reminders", true
	}
	if m := moveRE.FindStringSubmatch(q); m != nil {
		date := m[2]
		if offset, ok := map[string]int{"今天": 0, "明天": 1, "后天": 2}[date]; ok {
			date = now.In(china).AddDate(0, 0, offset).Format(time.DateOnly)
		}
		return fmt.Sprintf(`/tool reminder.move {"id":"%s","at":"%s %s"}`, m[1], date, m[3]), true
	}
	if m := cancelRE.FindStringSubmatch(q); m != nil {
		return "/cancel " + m[1], true
	}
	return natural(q, now)
}
