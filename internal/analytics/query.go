// Package analytics maps supported learning questions to a small query model.
package analytics

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type Metric string

const (
	Due            Metric = "due"
	Completed      Metric = "completed"
	OnTime         Metric = "on_time"
	Late           Metric = "late"
	CompletionRate Metric = "completion_rate"
	OnTimeRate     Metric = "on_time_rate"
	Carried        Metric = "carried"
	Carries        Metric = "carries"
	CarryRate      Metric = "carry_rate"
	Overview       Metric = "overview"
	ActualMinutes  Metric = "actual_minutes"
	PlannedMinutes Metric = "planned_minutes"
)

// CarryView narrows two specific questions without accepting user-provided
// sort keys, predicates or SQL fragments.
type CarryView string

const (
	RepeatedTasks CarryView = "repeated_tasks"
	LeadingTopics CarryView = "leading_topics"
)

// Query uses Beijing calendar dates and an exclusive End. Authentication and
// the observation time are separate inputs owned by the caller.
type Query struct {
	Metric     Metric
	Start, End string
	Topic      string
	Group      Group
	CarryView  CarryView `json:",omitempty"`
}

var (
	ErrQuestion   = errors.New("请指定一个时间范围和学习指标，例如「上周完成率」或「近7天有多少任务顺延」")
	ErrQuery      = errors.New("无效的学习指标或日期范围，单次最多查询 31 天")
	beijing       = time.FixedZone("UTC+08", 8*60*60)
	explicit      = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})(?:[至到~～](\d{4}-\d{2}-\d{2}))?`)
	recent        = regexp.MustCompile(`^(?:最近|近)(\d{1,2})天`)
	completeCount = regexp.MustCompile(`^(?:做完|完成)了(?:几|多少)(?:项|个)(?:学习)?(?:任务)?$`)
)

var metrics = map[string]Metric{
	"实际时长": ActualMinutes, "实际用时": ActualMinutes, "学习时长": ActualMinutes, "实际学习用时": ActualMinutes, "实际学习时长": ActualMinutes,
	"学了多久": ActualMinutes, "学习了多久": ActualMinutes, "学了多少分钟": ActualMinutes, "学了多少小时": ActualMinutes,
	"实际学了多久": ActualMinutes, "实际学了多少分钟": ActualMinutes, "实际学了多少小时": ActualMinutes,
	"计划时长": PlannedMinutes, "计划用时": PlannedMinutes, "计划分钟数": PlannedMinutes,
	"到期任务": Due, "到期任务数": Due, "有多少任务到期": Due, "到期多少项": Due,
	"完成任务数": Completed, "已完成任务数": Completed, "完成了多少任务": Completed, "完成了几项": Completed, "完成了多少项任务": Completed,
	"按时完成数": OnTime, "按时完成任务数": OnTime, "有多少项按时完成": OnTime, "多少任务按时完成": OnTime, "多少项按时完成": OnTime,
	"逾期补完数": Late, "逾期补完": Late, "有多少任务逾期补完": Late, "补完了几项": Late,
	"完成率": CompletionRate, "任务完成率": CompletionRate,
	"按时完成率": OnTimeRate, "准时完成率": OnTimeRate,
	"顺延任务数": Carried, "有多少任务顺延": Carried, "顺延了几项任务": Carried, "多少任务曾顺延": Carried, "有几项任务顺延了": Carried,
	"顺延次数": Carries, "顺延了几次": Carries, "一共顺延了多少次": Carries,
	"顺延率": CarryRate, "任务顺延率": CarryRate,
	"学习概览": Overview, "学习进度": Overview, "学习情况": Overview,
}

func Parse(question string, at time.Time) (Query, error) {
	if len([]rune(question)) > 128 || at.IsZero() || strings.ContainsFunc(question, unicode.IsControl) {
		return Query{}, ErrQuestion
	}
	q := cleanQuestion(question)
	for _, prefix := range []string{"请问", "帮我查一下", "帮我查", "查一下", "我想知道", "我的"} {
		q = strings.TrimPrefix(q, prefix)
	}
	start, end, rest, err := period(q, at)
	if err != nil {
		return Query{}, err
	}
	rest = strings.TrimPrefix(strings.TrimPrefix(rest, "，"), ",")
	rest = strings.TrimPrefix(rest, "的")
	rest = strings.TrimPrefix(rest, "我")
	out := Query{Start: start.Format(time.DateOnly), End: end.Format(time.DateOnly)}
	switch rest {
	case "哪些学习任务反复顺延", "哪些任务反复顺延", "哪些任务多次顺延", "哪些学习任务多次顺延", "反复顺延的任务":
		out.Metric, out.Group, out.CarryView = Carries, ByTask, RepeatedTasks
		return out, out.validate()
	case "哪个主题顺延最多", "哪个主题顺延次数最多", "哪些主题顺延最多", "顺延最多的主题":
		out.Metric, out.Group, out.CarryView = Carries, ByTopic, LeadingTopics
		return out, out.validate()
	}
	if completeCount.MatchString(rest) {
		rest = "完成任务数"
	}
	for _, suffix := range []string{"是多少", "怎么样", "有多少", "是多少项", "多少"} {
		if _, ok := metrics[rest]; ok {
			break
		}
		if x, found := strings.CutSuffix(rest, suffix); found {
			rest = x
			break
		}
	}
	metric, ok := metrics[rest]
	if !ok {
		return Query{}, ErrQuestion
	}
	out.Metric = metric
	return out, out.validate()
}

func period(q string, at time.Time) (start, end time.Time, rest string, err error) {
	y, m, d := at.In(beijing).Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, beijing)
	monday := today.AddDate(0, 0, -(int(today.Weekday())+6)%7)
	month := time.Date(y, m, 1, 0, 0, 0, 0, beijing)
	for _, p := range []struct {
		aliases    []string
		start, end time.Time
	}{
		{[]string{"最近两周", "近两周", "最近二周", "近二周", "最近2周", "近2周", "过去两周"}, today.AddDate(0, 0, -13), today.AddDate(0, 0, 1)},
		{[]string{"今天", "今日"}, today, today.AddDate(0, 0, 1)},
		{[]string{"昨天", "昨日"}, today.AddDate(0, 0, -1), today},
		{[]string{"上周", "上一周", "上星期"}, monday.AddDate(0, 0, -7), monday},
		{[]string{"本周", "这周"}, monday, monday.AddDate(0, 0, 7)},
		{[]string{"上个月", "上月"}, month.AddDate(0, -1, 0), month},
		{[]string{"这个月", "本月"}, month, month.AddDate(0, 1, 0)},
	} {
		for _, alias := range p.aliases {
			if after, yes := strings.CutPrefix(q, alias); yes {
				return p.start, p.end, after, nil
			}
		}
	}
	if match := explicit.FindStringSubmatch(q); match != nil {
		start, err = parseDate(match[1])
		if err != nil {
			return start, end, "", err
		}
		end = start
		if match[2] != "" {
			end, err = parseDate(match[2])
			if err != nil {
				return start, end, "", err
			}
		}
		return start, end.AddDate(0, 0, 1), q[len(match[0]):], nil
	}
	for i, word := range []rune("一二三四五六七八九十") {
		for _, prefix := range []string{"最近", "近"} {
			if tail, ok := strings.CutPrefix(q, prefix+string(word)+"天"); ok {
				return today.AddDate(0, 0, -i), today.AddDate(0, 0, 1), tail, nil
			}
		}
	}
	if match := recent.FindStringSubmatch(q); match != nil {
		n, _ := strconv.Atoi(match[1])
		if n < 1 || n > 31 {
			return start, end, "", ErrQuery
		}
		return today.AddDate(0, 0, 1-n), today.AddDate(0, 0, 1), q[len(match[0]):], nil
	}
	return start, end, "", ErrQuestion
}

func parseDate(s string) (time.Time, error) {
	t, err := time.ParseInLocation(time.DateOnly, s, beijing)
	if err != nil || t.Year() < 2000 || t.Year() > 2100 {
		return time.Time{}, ErrQuery
	}
	return t, nil
}

func (q Query) validate() error {
	switch q.Metric {
	case Due, Completed, OnTime, Late, CompletionRate, OnTimeRate, Carried, Carries, CarryRate, Overview, ActualMinutes, PlannedMinutes:
	default:
		return ErrQuery
	}
	start, e := parseDate(q.Start)
	end, f := parseDate(q.End)
	if e != nil || f != nil || !end.After(start) || end.After(start.AddDate(0, 0, 31)) {
		return ErrQuery
	}
	switch q.Group {
	case "", ByTopic, ByDay, ByWeek, ByTask:
	default:
		return ErrQuery
	}
	switch q.CarryView {
	case "":
	case RepeatedTasks:
		if q.Metric != Carries || q.Group != ByTask {
			return ErrQuery
		}
	case LeadingTopics:
		if q.Metric != Carries || q.Group != ByTopic || q.Topic != "" {
			return ErrQuery
		}
	default:
		return ErrQuery
	}
	if q.Topic != "" {
		if canonical, ok := Topic(q.Topic); !ok || canonical != q.Topic {
			return ErrQuery
		}
	}
	return nil
}

type Counts struct {
	Due, Completed, OnTime, Late, Carried, Carries          int64
	PlannedMinutes, PlannedCount, ActualMinutes, TimedCount int64
}
