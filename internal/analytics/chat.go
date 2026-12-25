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
var ErrDifficulty = errors.New("请明确追问条件，当前未采集任务难度，可按主题、日期或任务查看")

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
	if !errors.Is(err, ErrQuestion) || len([]rune(question)) > 128 || strings.ContainsFunc(question, unicode.IsControl) {
		return Query{}, err
	}
	text := cleanQuestion(question)
	// A complete question can end in one grouping phrase, with an optional comma.
	for suffix, group := range dimensions {
		first, ok := strings.CutSuffix(text, suffix)
		if !ok || first == "" || group == "" {
			continue
		}
		first = strings.TrimSuffix(strings.TrimSuffix(first, ","), "，")
		q, e := Parse(first, at)
		if e != nil {
			return Query{}, e
		}
		if q.CarryView != "" && q.Group != group {
			return Query{}, ErrFollowup
		}
		q.Group = group
		return q, q.validate()
	}
	if previous != nil && previous.Scope == scope && previous.Query.validate() == nil {
		switch text {
		case "给我按难度排序", "按难度排序", "按难度从高到低排序", "按难度从低到高排序":
			return Query{}, ErrDifficulty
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
		if q.Group != group {
			q.CarryView = ""
		}
		q.Group = group
	case all:
		q.Topic = ""
	default:
		if metric, ok := metrics[operand]; ok && !strings.HasPrefix(text, "只看") {
			q.Metric, q.CarryView = metric, ""
			return q, q.validate()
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
		if q.CarryView == LeadingTopics {
			// A single topic asks for its actual count, including zero.
			q.CarryView = ""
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

// A wholly unmeasured cohort should not replace the last useful query.
func (q Query) MissingDuration(table Table) bool {
	if q.Metric != ActualMinutes && q.Metric != PlannedMinutes {
		return false
	}
	for _, r := range table.Rows {
		if q.Metric == ActualMinutes && r.TimedCount > 0 || q.Metric == PlannedMinutes && r.PlannedCount > 0 {
			return false
		}
	}
	return true
}

func (q Query) FormatTable(table Table) string {
	end, _ := parseDate(q.End)
	topic := q.Topic
	if topic == "" {
		topic = "全部主题"
	}
	title := fmt.Sprintf("%s 至 %s（北京时间） · %s", q.Start, end.AddDate(0, 0, -1).Format(time.DateOnly), topic)
	if q.MissingDuration(table) {
		if table.Truncated {
			return fmt.Sprintf("%s\n仅显示前 %d 行，所示任务的时长未知，请缩小日期或主题范围。", title, TableLimit)
		}
		if q.Metric == ActualMinutes {
			return title + "\n当前未采集实际学习用时（所示范围），时长未知。完成时可发 /done 计划编号 步骤编号 实际分钟。"
		}
		return title + "\n所示范围内的计划时长未知。"
	}
	if len(table.Rows) == 0 || q.Group == "" && table.Rows[0].Due == 0 {
		switch q.CarryView {
		case RepeatedTasks:
			return title + "\n该范围暂无顺延至少两次的已到期根任务。仅统计首次到期日在该范围内的完整事件任务。"
		case LeadingTopics:
			return title + "\n该范围暂无可排名的顺延记录。仅统计首次到期日在该范围内且已到期的完整事件任务。"
		}
		return title + "\n该范围暂无已到期的完整事件任务。旧计划快照可用 /learn week 查看。"
	}
	var out strings.Builder
	fmt.Fprintln(&out, title)
	switch q.CarryView {
	case RepeatedTasks:
		fmt.Fprintln(&out, "反复顺延 · 截至查询时同一根任务至少顺延两次，按次数降序")
	case LeadingTopics:
		fmt.Fprintln(&out, "顺延最多的主题 · 截至查询时按顺延事件数比较，含并列第一")
	}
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
	case ActualMinutes:
		out.WriteString("只加总当前已完成且本人填报的分钟数，按首次到期日归属。未计时的完成项用时未知。")
	case PlannedMinutes:
		out.WriteString("只加总首次确认时记录的计划分钟数，缺失时长未知。")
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
	return map[Metric]string{ActualMinutes: "实际用时", PlannedMinutes: "计划时长", Due: "到期任务数", Completed: "完成任务数", OnTime: "按时完成数", Late: "逾期补完数",
		Carried: "顺延任务数", Carries: "顺延次数", CompletionRate: "完成率", OnTimeRate: "按时完成率", CarryRate: "顺延率"}[m]
}

func metricValue(m Metric, c Counts) string {
	switch m {
	case ActualMinutes:
		if c.TimedCount == 0 {
			return "未知"
		}
		return fmt.Sprintf("%d 分钟（已计时 %d/%d 项完成任务）", c.ActualMinutes, c.TimedCount, c.Completed)
	case PlannedMinutes:
		if c.PlannedCount == 0 {
			return "未知"
		}
		return fmt.Sprintf("%d 分钟（有记录 %d/%d 项）", c.PlannedMinutes, c.PlannedCount, c.Due)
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
