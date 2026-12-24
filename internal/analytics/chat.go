package analytics

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"personal-agent/internal/learning"
)

type Group string

const (
	ByTopic    Group = "topic"
	ByDay      Group = "day"
	ByWeek     Group = "week"
	ByTask     Group = "task"
	Untagged         = "未标注"
	TableLimit       = 20
)

// Conversation is the last authorized query for one account and project.
// It holds resolved dates, so changing topics after midnight preserves the period.
type Conversation struct {
	Scope learning.Scope
	Query Query
}

var ErrContext = errors.New("当前项目没有可继续的查询，请先问一个带周期和指标的问题，例如「上周完成率」")
var ErrFollowup = errors.New("请明确追问条件，例如「只看 Go 主题」「换成上周」「按周拆开」或「换成按时完成率」")

func Topic(input string) (string, bool) {
	label := strings.ToLower(strings.TrimSpace(input))
	runes := []rune(label)
	if len(runes) == 0 || len(runes) > 24 || !(unicode.IsLetter(runes[0]) || unicode.IsDigit(runes[0])) {
		return "", false
	}
	for _, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("-_.+", r) {
			return "", false
		}
	}
	return label, true
}

func cleanQuestion(question string) string {
	return strings.TrimRight(strings.Join(strings.Fields(question), ""), "？?。！!")
}

var dimensions = map[string]Group{
	"按主题": ByTopic, "按主题拆开": ByTopic,
	"按天": ByDay, "按天拆开": ByDay, "按日拆开": ByDay,
	"按周": ByWeek, "按周拆开": ByWeek,
	"按任务": ByTask, "按任务拆开": ByTask, "按任务明细": ByTask,
	"看汇总": "",
}

// Resolve starts a fresh query on a complete question and uses context only
// for a recognized refinement. The scope comes from the authenticated host.
func Resolve(question string, scope learning.Scope, previous *Conversation, at time.Time) (Query, error) {
	fresh, err := Parse(question, at)
	if err == nil {
		return fresh, nil
	}
	if errors.Is(err, ErrTimeSpent) || len([]rune(question)) > 128 || strings.ContainsFunc(question, unicode.IsControl) {
		return Query{}, err
	}
	text := cleanQuestion(question)
	// A complete question can include a group after a comma.
	if first, next, ok := strings.Cut(strings.ReplaceAll(text, "，", ","), ","); ok {
		if group, valid := dimensions[next]; valid {
			q, e := Parse(first, at)
			if e != nil {
				return Query{}, e
			}
			q.Group = group
			return q, nil
		}
	}
	group, by := dimensions[text]
	operand := ""
	for _, prefix := range []string{"只看", "换成", "改成"} {
		if after, ok := strings.CutPrefix(text, prefix); ok {
			operand = after
			break
		}
	}
	all := text == "看全部主题" || text == "取消主题筛选"
	if !by && !all && operand == "" {
		return Query{}, err
	}
	if previous == nil || previous.Scope != scope || previous.Query.validate() != nil {
		return Query{}, ErrContext
	}
	q := previous.Query
	switch {
	case by:
		q.Group = group
	case all:
		q.Topic = ""
	default:
		if metric, ok := metrics[operand]; ok && !strings.HasPrefix(text, "只看") {
			q.Metric = metric
			return q, nil
		}
		start, end, rest, e := period(operand, at)
		if e == nil {
			q.Start, q.End = start.Format(time.DateOnly), end.Format(time.DateOnly)
			if rest == "" || rest == "的" {
				return q, q.validate()
			}
			operand = rest
		} else if errors.Is(e, ErrQuery) {
			return Query{}, e
		}
		// Require an explicit topic marker to avoid guessing a period or metric.
		label, marked := strings.CutSuffix(operand, "主题")
		if !marked && strings.HasPrefix(text, "只看") {
			label, marked = strings.CutSuffix(operand, "的")
		}
		if !marked {
			return Query{}, ErrFollowup
		}
		label, ok := Topic(label)
		if !ok {
			return Query{}, ErrFollowup
		}
		q.Topic = label
	}
	return q, q.validate()
}

type Row struct {
	Label string
	Counts
}

type Table struct {
	Rows      []Row
	Truncated bool
}

func (q Query) FormatTable(table Table) string {
	end, _ := parseDate(q.End)
	topic := q.Topic
	if topic == "" {
		topic = "全部主题"
	}
	title := fmt.Sprintf("%s 至 %s（北京时间） · %s", q.Start, end.AddDate(0, 0, -1).Format(time.DateOnly), topic)
	if len(table.Rows) == 0 || q.Group == "" && table.Rows[0].Due == 0 {
		return title + "\n该范围暂无已到期的完整事件任务。旧计划快照可用 /learn week 查看。"
	}
	var out strings.Builder
	fmt.Fprintln(&out, title)
	heading := map[Group]string{"": "范围", ByTopic: "主题", ByDay: "到期日", ByWeek: "到期周（周一）", ByTask: "根任务"}[q.Group]
	if q.Metric == Overview {
		fmt.Fprintf(&out, "%s | 到期 | 完成 | 按时 | 逾期补完 | 顺延任务/次数\n", heading)
		for _, r := range table.Rows {
			fmt.Fprintf(&out, "%s | %d | %s | %s | %d | %d/%d\n", r.Label, r.Due, percentage(r.Completed, r.Due), percentage(r.OnTime, r.Due), r.Late, r.Carried, r.Carries)
		}
	} else {
		fmt.Fprintf(&out, "%s | 到期 | %s\n", heading, metricName(q.Metric))
		for _, r := range table.Rows {
			fmt.Fprintf(&out, "%s | %d | %s\n", r.Label, r.Due, metricValue(q.Metric, r.Counts))
		}
	}
	if table.Truncated {
		fmt.Fprintf(&out, "仅显示前 %d 行，请缩小日期或主题范围。\n", TableLimit)
	}
	out.WriteString("口径：按根任务首次到期日分组，仅统计已到期且有完整事件的任务。")
	switch q.Metric {
	case Completed, CompletionRate:
		out.WriteString("完成按截至查询时的状态，完成率为完成数 ÷ 到期数。")
	case OnTime, OnTimeRate:
		out.WriteString("按时以原截止前的状态计，按时完成率为按时数 ÷ 到期数。")
	case Late:
		out.WriteString("逾期补完是目前已完成，且本次完成发生在原截止之后。")
	case Carries, Carried, CarryRate:
		out.WriteString("曾顺延按根任务去重，顺延次数按事件计，顺延率为曾顺延数 ÷ 到期数。")
	case Overview:
		out.WriteString("完成看当前状态，按时看原截止前状态。两种比例的分母均为到期数。")
	}
	return out.String()
}

func metricName(m Metric) string {
	return map[Metric]string{Due: "到期任务数", Completed: "完成任务数", OnTime: "按时完成数", Late: "逾期补完数",
		Carried: "顺延任务数", Carries: "顺延次数", CompletionRate: "完成率", OnTimeRate: "按时完成率", CarryRate: "顺延率"}[m]
}

func metricValue(m Metric, c Counts) string {
	switch m {
	case CompletionRate:
		return percentage(c.Completed, c.Due)
	case OnTimeRate:
		return percentage(c.OnTime, c.Due)
	case CarryRate:
		return percentage(c.Carried, c.Due)
	}
	n := map[Metric]int64{Due: c.Due, Completed: c.Completed, OnTime: c.OnTime, Late: c.Late, Carried: c.Carried, Carries: c.Carries}[m]
	return fmt.Sprint(n)
}

func percentage(n, d int64) string {
	if d == 0 {
		return "暂无"
	}
	return fmt.Sprintf("%d/%d（%.1f%%）", n, d, 100*float64(n)/float64(d))
}
