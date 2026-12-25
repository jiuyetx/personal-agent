package diagnosis

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"personal-agent/internal/learning"
	"personal-agent/internal/quiz"
)

const (
	MinMinutes = 10
	MaxMinutes = 120
)

type Task struct {
	Ref       learning.StepRef
	Due, Text string
	Minutes   int
}

type Attempt struct {
	ID, Topic, Key, Version string
	Decision                quiz.Decision
	At                      time.Time
}

type Action string

const (
	AdvanceTask Action = "advance_task"
	ReviewTasks Action = "review_tasks"
	RetryQuiz   Action = "retry_quiz"
	CheckGrade  Action = "check_grade"
	SelfTest    Action = "self_test"
	Summarize   Action = "summarize"
)

type Block struct {
	Action  Action
	Minutes int
}

type Option struct {
	Title  string
	Blocks [3]Block
}

type Recommendation struct {
	Task                            *Task
	Attempt                         *Attempt
	QuizAvailable                   bool
	HasPrinciple, HasCounterexample bool
	Options                         [2]Option
}

// Recommend allocates the same explicit budget under two priorities. The
// caller supplies only approved open tasks and observed quiz decisions.
func Recommend(minutes int, tasks []Task, attempts []Attempt, quizAvailable bool) Recommendation {
	if minutes < MinMinutes || minutes > MaxMinutes {
		return Recommendation{}
	}
	r := Recommendation{QuizAvailable: quizAvailable}
	taskAction, drill := ReviewTasks, SelfTest
	if len(tasks) != 0 {
		task := slices.MinFunc(tasks, func(a, b Task) int {
			return cmp.Or(strings.Compare(a.Due, b.Due), strings.Compare(a.Ref.PlanID, b.Ref.PlanID), cmp.Compare(a.Ref.Step, b.Ref.Step))
		})
		r.Task, taskAction = &task, AdvanceTask
	}
	if quizAvailable && len(attempts) != 0 {
		attempt := slices.MinFunc(attempts, func(a, b Attempt) int {
			return cmp.Or(cmp.Compare(decisionPriority(a.Decision), decisionPriority(b.Decision)), b.At.Compare(a.At), strings.Compare(a.ID, b.ID))
		})
		r.Attempt = &attempt
		switch attempt.Decision {
		case quiz.Fail:
			drill = RetryQuiz
		case quiz.Pending:
			drill = CheckGrade
		}
	}
	check := max(2, minutes/6)
	main := (minutes - check) * 3 / 4
	support := minutes - check - main
	taskFirst := "优先处理截止任务"
	if r.Task == nil {
		taskFirst = "优先整理学习目标"
	}
	drillFirst := "优先做诊断练习"
	if drill == RetryQuiz || drill == CheckGrade {
		drillFirst = "优先核对测验"
	}
	r.Options = [2]Option{
		{Title: taskFirst, Blocks: r.allocate(minutes, check, Block{taskAction, main}, Block{drill, support})},
		{Title: drillFirst, Blocks: r.allocate(minutes, check, Block{drill, main}, Block{taskAction, support})},
	}
	return r
}

func decisionPriority(d quiz.Decision) int {
	switch d {
	case quiz.Fail:
		return 0
	case quiz.Pending:
		return 1
	default:
		return 2
	}
}

func (r Recommendation) allocate(minutes, check int, first, second Block) [3]Block {
	if r.Task != nil {
		for _, block := range []*Block{&first, &second} {
			if block.Action == AdvanceTask {
				block.Minutes = min(block.Minutes, r.Task.Minutes)
			}
		}
	}
	// Give unused task minutes to the active practice instead of proposing
	// more time than the task was estimated to take.
	remaining := minutes - check - first.Minutes - second.Minutes
	if first.Action == AdvanceTask {
		second.Minutes += remaining
	} else {
		first.Minutes += remaining
	}
	return [3]Block{first, second, {Summarize, check}}
}

func (r Recommendation) Display() string {
	var out strings.Builder
	if r.Task != nil && r.Task.Ref.PlanID == "" {
		fmt.Fprintf(&out, "试用任务 · %s · 预算 %d 分钟\n", r.Task.Text, r.Task.Minutes)
	} else if r.Task != nil {
		fmt.Fprintf(&out, "最近截止待办 · %s 第 %d 项 · %s · 计划 %d 分钟\n",
			r.Task.Ref.PlanID, r.Task.Ref.Step, r.Task.Due, r.Task.Minutes)
	} else {
		fmt.Fprintln(&out, "当前项目没有已确认的待办。")
	}
	switch {
	case !r.QuizAvailable:
		fmt.Fprintln(&out, "测验记录暂不可用，先用诊断练习取样。")
	case r.Attempt == nil:
		fmt.Fprintln(&out, "近 30 天暂无可用答卷，先用诊断练习取样。")
	default:
		fmt.Fprintf(&out, "近期测验 · %s · %s · %s。\n", r.Attempt.ID, r.Attempt.Topic, quiz.Status(r.Attempt.Decision))
		if r.Attempt.Decision == quiz.Fail {
			fmt.Fprintln(&out, "待验证推测 · 这道题遗漏的评分点也可能出现在同考点新题，可用换题复测。")
		}
	}
	fmt.Fprintln(&out, "待核实 · 任务计划时长和本次预算都属于计划数据，当前证据无法判断实际用时或完成率变化的原因。")
	for i, opt := range r.Options {
		if opt.Title == "" {
			continue
		}
		total := 0
		for _, b := range opt.Blocks {
			total += b.Minutes
		}
		fmt.Fprintf(&out, "建议 %c · %s · 共 %d 分钟\n", 'A'+i, opt.Title, total)
		for _, b := range opt.Blocks {
			fmt.Fprintf(&out, "- %d 分钟 · %s\n", b.Minutes, r.Describe(b))
		}
	}
	return strings.TrimSpace(out.String())
}

// Only scheduled actions survive into plans and archives. Neither a note's
// text nor its identifier is needed to describe the exercise.
func (r Recommendation) noteExercise() string {
	switch {
	case r.HasPrinciple && r.HasCounterexample:
		return "，对照原理笔记解释反例"
	case r.HasPrinciple:
		return "，用原理笔记核对推理"
	case r.HasCounterexample:
		return "，用反例笔记检查边界"
	default:
		return ""
	}
}

func (r Recommendation) Describe(b Block) string {
	switch b.Action {
	case AdvanceTask:
		text := []rune(r.Task.Text)
		label := string(text[:min(60, len(text))])
		if len(text) > 60 {
			label += "…"
		}
		if b.Minutes < r.Task.Minutes {
			return "拆出可核验的一小步并推进 · " + label
		}
		return "推进最近截止待办 · " + label
	case ReviewTasks:
		return "选一个近期目标，写下可检验的完成标准"
	case RetryQuiz:
		return "闭卷重答近期未通过题，再用 /quiz review " + r.Attempt.ID + " 核对评分点" + r.noteExercise()
	case CheckGrade:
		return "用 /quiz review " + r.Attempt.ID + " 核对待复核答卷，记录需要确认的评分点" + r.noteExercise()
	case SelfTest:
		return "做一道当前主题的诊断题，记录例子和依据" + r.noteExercise()
	default:
		return "记录完成项、实际用时和待核实问题"
	}
}
