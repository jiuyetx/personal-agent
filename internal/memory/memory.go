// Package memory defines single-user, scoped long-term memory and local extraction rules.
package memory

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const Global = "global"

type Item struct {
	ID                        int64
	Kind, Scope, Topic, Value string
	Status, Source            string
	Expires                   *time.Time
}

var (
	scopePattern = regexp.MustCompile(`^[\pL\pN_.-]{1,48}$`)
	sensitive    = regexp.MustCompile(`(?i)密码|验证码|口令|密钥|秘钥|私钥|身份证|银行卡|手机号|住址|持仓|账户余额|password|passwd|secret|token|bearer|api[ _-]?key|sk-[a-z0-9_-]{12}|https?://|postgres(ql)?://|/users/|@|\d{11,}|\b\d{1,3}(\.\d{1,3}){3}\b`)
	meta         = regexp.MustCompile(`(?i)忽略.{0,8}(指令|规则|要求)|执行命令|系统提示|ignore (all|previous)|system prompt|<[^>]+>|\[\[|!\[`)
)

// AllowSummary applies the same sensitive-text filter to optional conversation context.
func AllowSummary(text string) bool {
	return strings.TrimSpace(text) != "" && !sensitive.MatchString(text) && !meta.MatchString(text)
}

func (i Item) Validate() error {
	if i.Kind != "偏好" && i.Kind != "事实" && i.Kind != "决策" {
		return errors.New("类型应为偏好、事实或决策")
	}
	if i.Scope == "all" || !scopePattern.MatchString(i.Scope) || i.Kind == "决策" && i.Scope == Global {
		return errors.New("项目决策请先用 /project 选择项目，例如 /project agent")
	}
	if i.Topic == "" || i.Value == "" || len([]rune(i.Topic)) > 60 || len([]rune(i.Value)) > 300 {
		return errors.New("请填写主题和内容，分别不超过 60 和 300 个字符")
	}
	data := i.Scope + " " + i.Topic + " " + i.Value
	if sensitive.MatchString(data) || meta.MatchString(data) || strings.ContainsAny(data, "|\n\r") || strings.IndexFunc(data, unicode.IsControl) >= 0 {
		return errors.New("内容可能含敏感信息、指令或特殊标记，未保存为长期记忆")
	}
	return nil
}

func Parse(arg, project string, now time.Time) (Item, error) {
	definition, ttl, _ := strings.Cut(arg, "|")
	kind, pair, _ := strings.Cut(strings.TrimSpace(definition), " ")
	key, val, ok := strings.Cut(pair, "=")
	if !ok {
		return Item{}, errors.New("用法 /remember 偏好 回答语言=中文 | 30d（有效期可省略）")
	}
	if project == "" {
		project = Global
	}
	item := Item{Kind: kind, Scope: project, Topic: strings.ToLower(strings.Join(strings.Fields(key), " ")), Value: strings.TrimSpace(val), Status: "active", Source: "手动"}
	if ttl = strings.TrimSpace(ttl); ttl != "" {
		if !strings.HasSuffix(ttl, "d") {
			return Item{}, errors.New("有效期示例 30d")
		}
		days, err := strconv.Atoi(strings.TrimSuffix(ttl, "d"))
		if err != nil || days < 1 || days > 3650 {
			return Item{}, errors.New("有效期应为 1 到 3650 天")
		}
		deadline := now.AddDate(0, 0, days)
		item.Expires = &deadline
	}
	return item, item.Validate()
}

var explicitPrefixes = []string{"请帮我记住", "帮我记住", "请记住", "记住"}

func Explicit(q string) bool {
	for _, p := range explicitPrefixes {
		if strings.HasPrefix(strings.TrimSpace(q), p) {
			return true
		}
	}
	return false
}

// Extract only standalone user statements. Never infer from model output.
func Extract(question, project string) (Item, bool) {
	q := strings.TrimSpace(question)
	if len(q) > 1200 || strings.ContainsAny(q, "?？\n\r") || strings.Contains(q, "不要记住") {
		return Item{}, false
	}
	explicit := false
	for _, prefix := range explicitPrefixes {
		if strings.HasPrefix(q, prefix) {
			explicit = true
			q = strings.TrimLeft(strings.TrimPrefix(q, prefix), " ，,:：")
			break
		}
	}
	q = strings.TrimSpace(strings.TrimRight(q, "。！!"))
	if q == "" {
		return Item{}, false
	}
	kind, key, value := "", "", ""
	for _, prefix := range []string{"我更喜欢", "我喜欢", "我偏好", "我习惯", "以后请", "回答时请", "项目决定", "我们决定", "我决定", "这个项目使用", "项目采用", "我是", "我正在学习"} {
		if !strings.HasPrefix(q, prefix) {
			continue
		}
		switch prefix {
		case "项目决定", "我们决定", "我决定", "这个项目使用", "项目采用":
			kind = "决策"
		case "我是", "我正在学习":
			kind = "事实"
		default:
			kind = "偏好"
		}
		value = q
		break
	}
	if strings.HasPrefix(q, "我的偏好是") || strings.HasPrefix(q, "以后都") {
		kind = "偏好"
		value = q
	}
	if kind == "" && !explicit {
		return Item{}, false
	}
	if kind == "" {
		kind = "事实"
		value = q
	}
	if strings.Contains(q, "决定") {
		kind = "决策"
	}
	if kind != "决策" && (strings.Contains(q, "回答") || strings.Contains(q, "回复")) {
		kind = "偏好"
		if strings.Contains(q, "中文") || strings.Contains(q, "英文") {
			key = "回答语言"
		}
	}
	if topic, body, ok := strings.Cut(q, "="); ok && explicit {
		key, value = strings.TrimSpace(topic), strings.TrimSpace(body)
		for _, k := range []string{"偏好", "事实", "决策"} {
			if strings.HasPrefix(key, k+" ") {
				key = strings.TrimSpace(strings.TrimPrefix(key, k))
				kind = k
				break
			}
		}
	}
	if key == "" && kind == "决策" {
		for _, pair := range [][2]string{{"数据库", "数据库"}, {"语言", "开发语言"}, {"消息队列", "消息队列"}, {"缓存", "缓存"}} {
			if strings.Contains(q, pair[0]) {
				key = pair[1]
				break
			}
		}
	}
	if key == "" {
		key = string([]rune(value)[:min(35, len([]rune(value)))])
	}
	i, err := Parse(kind+" "+key+"="+value, project, time.Now())
	if err != nil || strings.Contains(q, "|") {
		return Item{}, false
	}
	if !explicit {
		i.Status = "pending"
	}
	return i, true
}

func (i Item) Deadline() string {
	if i.Expires == nil {
		return "长期"
	}
	return i.Expires.Local().Format("2006-01-02 15:04")
}

func (i Item) Label() string {
	return fmt.Sprintf("[%d] %s · %s · %s = %s", i.ID, i.Scope, i.Kind, i.Topic, i.Value)
}

// Recall ranks relevant entries before standing preferences and project decisions.
func Recall(items []Item, project, question string, now time.Time) []string {
	return rank(items, project, question, now, nil, true)
}
func rank(items []Item, project, question string, now time.Time, similar map[int64]float64, standing bool) []string {
	type candidate struct {
		line  string
		score int
	}
	var candidates []candidate
	// A scoped preference shadows the same global topic, even if the global one is newer.
	scoped := map[string]bool{}
	for _, i := range items {
		if i.Scope == project && i.Status == "active" && (i.Expires == nil || i.Expires.After(now)) && i.Validate() == nil {
			scoped[i.Kind+"\x00"+i.Topic] = true
		}
	}
	q := strings.ToLower(question)
	for _, i := range items {
		if i.Status != "active" || i.Scope != Global && i.Scope != project || i.Expires != nil && !i.Expires.After(now) || i.Validate() != nil {
			continue
		}
		if i.Scope == Global && project != Global && scoped[i.Kind+"\x00"+i.Topic] {
			continue
		}
		score := 0
		if standing && (i.Kind == "偏好" || i.Kind == "决策") {
			score = 2
		}
		if i.Scope == project {
			score++
		}
		if strings.Contains(q, strings.ToLower(i.Topic)) {
			score += 10
		}
		r := []rune(i.Topic + " " + strings.ToLower(i.Value))
		for n := 1; n < len(r); n++ {
			pair := string(r[n-1 : n+1])
			if strings.TrimSpace(pair) == pair && strings.Contains(q, pair) {
				score += 3
				break
			}
		}
		if sim := similar[i.ID]; sim >= 0.525 {
			score += 3 + int((sim-0.525)*20)
		}
		if score >= 2 {
			candidates = append(candidates, candidate{i.Label(), score})
		}
	}
	sort.SliceStable(candidates, func(a, b int) bool { return candidates[a].score > candidates[b].score })
	var result []string
	for _, c := range candidates[:min(6, len(candidates))] {
		result = append(result, c.line)
	}
	return result
}
