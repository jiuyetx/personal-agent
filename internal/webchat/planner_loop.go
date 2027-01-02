package webchat

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"unicode/utf8"
)

// plannerDisabled reports whether the operator emergency bypass is active.
func plannerDisabled() bool {
	return strings.TrimSpace(os.Getenv("WEBCHAT_NO_PLANNER")) == "1"
}

type delegationPlan struct {
	ShouldPlan         bool
	NeedsClarification bool
	Payload            chatPlanPayload
}

var (
	delegationActionHints = []string{
		"帮我安排", "安排一下", "规划一下", "帮我规划", "做个计划", "制定计划",
		"整理一下", "梳理一下", "对比一下", "帮我挑", "帮我选", "综合看看",
		"统筹", "排期", "行程", "周末怎么过", "周末安排", "这周怎么安排",
		"plan my", "organize my", "schedule my", "compare and recommend",
		"help me plan", "put together a plan",
	}
	delegationScopeHints = []string{
		"周末", "这周", "下周", "明天", "后天", "今天", "日程", "日历", "天气",
		"邮件", "待办", "提醒", "旅行", "出行", "放松", "舒服", "约会", "聚餐",
		"weekend", "this week", "next week", "tomorrow", "calendar", "weather", "trip",
	}
	delegationSimpleDirectPrefixes = []string{
		"今天几号", "现在几点", "几点了", "你好", "在吗", "谢谢", "翻译", "解释一下",
		"什么是", "what time", "what date", "hello", "hi", "thanks", "translate",
	}
	delegationVagueHints = []string{
		"舒服点", "随便", "看着办", "放松一下", "怎么过", "有什么推荐", "安排得",
		"nice weekend", "relaxing", "something fun", "figure out",
	}
)

// classifyDelegation uses O(1) pure-Go lexical rules (zero DB/model calls) to
// distinguish multi-hop personal delegation requests from ordinary fast chat.
func classifyDelegation(question string) delegationPlan {
	if plannerDisabled() {
		return delegationPlan{}
	}
	q := strings.TrimSpace(question)
	if q == "" || utf8.RuneCountInString(q) < 4 {
		return delegationPlan{}
	}
	lower := strings.ToLower(q)
	for _, prefix := range delegationSimpleDirectPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return delegationPlan{}
		}
	}

	hasAction := planContainsAny(lower, delegationActionHints)
	hasScope := planContainsAny(lower, delegationScopeHints)
	if !hasAction {
		return delegationPlan{}
	}
	// Pure single-action commands without a broader planning scope stay on the
	// regular tool path unless the prompt is multi-clause.
	if !hasScope && !strings.ContainsAny(q, "，,、;；") && utf8.RuneCountInString(q) < 18 {
		return delegationPlan{}
	}

	steps, families := buildInitialPlanSteps(lower)
	needsClarify := planContainsAny(lower, delegationVagueHints) && utf8.RuneCountInString(q) < 32
	return delegationPlan{
		ShouldPlan:         true,
		NeedsClarification: needsClarify,
		Payload: chatPlanPayload{
			Goal:         clipRunes(q, 120),
			Steps:        steps,
			CurrentStep:  1,
			ToolFamilies: families,
		},
	}
}

func buildInitialPlanSteps(lower string) ([]chatPlanStep, []string) {
	families := []string{"memory"}
	steps := []chatPlanStep{
		{Index: 1, Title: "梳理需求与已知偏好", ToolFamily: "memory", Status: planStepRunning},
	}
	addStep := func(title, family string) {
		if len(steps) >= planMaxSteps {
			return
		}
		steps = append(steps, chatPlanStep{
			Index:      len(steps) + 1,
			Title:      title,
			ToolFamily: family,
			Status:     planStepPending,
		})
		if family == "" {
			return
		}
		for _, f := range families {
			if f == family {
				return
			}
		}
		families = append(families, family)
	}

	if planContainsAny(lower, []string{"日程", "日历", "周末", "这周", "下周", "明天", "今天", "排期", "行程", "weekend", "schedule", "calendar"}) {
		addStep("查看相关日程与空闲时段", "calendar")
	}
	if planContainsAny(lower, []string{"邮件", "收件箱", "mail", "email", "inbox"}) {
		addStep("核查相关邮件信息", "gmail")
	}
	if planContainsAny(lower, []string{"天气", "周末", "出行", "旅行", "户外", "晴", "雨", "weather", "trip"}) {
		addStep("补充外部天气或公开参考信息", "openworld")
	}
	addStep("汇总条件并生成可执行建议", "")

	// Guarantee 2..6 steps invariant.
	if len(steps) < planMinSteps {
		addStep("整理最终建议", "")
	}
	return steps, families
}

func planContainsAny(s string, needles []string) bool {
	for _, needle := range needles {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

// plannerContextBlock formats an active plan (and any resolved clarification
// choice) into a concise snippet for injection via chatExtras (withExtras).
func plannerContextBlock(plan chatPlan) string {
	if len(plan.Payload.Steps) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Active read-only task plan:\n")
	if plan.Payload.Goal != "" {
		fmt.Fprintf(&b, "- Goal: %s\n", plan.Payload.Goal)
	}
	step, total := planProgressNumbers(&plan)
	if total > 0 {
		fmt.Fprintf(&b, "- Progress: step %d/%d\n", step, total)
	}
	for _, s := range plan.Payload.Steps {
		fmt.Fprintf(&b, "  %d. [%s] %s\n", s.Index, s.Status, s.Title)
	}
	if len(plan.Payload.ResolvedParams) > 0 {
		keys := make([]string, 0, len(plan.Payload.ResolvedParams))
		for k := range plan.Payload.ResolvedParams {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteString("- User clarification choices:\n")
		for _, k := range keys {
			fmt.Fprintf(&b, "  - %s: %s\n", k, plan.Payload.ResolvedParams[k])
		}
	}
	b.WriteString("- Stay read-only unless proposing an explicit approval action; do not repeat identical tool calls; if a source fails, switch sources or clearly state what could not be verified.")
	return b.String()
}

// advancePlanProgress advances the current step cursor after a tool round.
func advancePlanProgress(plan *chatPlan, stalled bool) {
	if plan == nil || len(plan.Payload.Steps) == 0 {
		return
	}
	if stalled {
		plan.Payload.StallCount++
		return
	}
	plan.Payload.StallCount = 0
	cur := plan.Payload.CurrentStep
	if cur < 1 {
		cur = 1
	}
	if cur <= len(plan.Payload.Steps) {
		plan.Payload.Steps[cur-1].Status = planStepDone
	}
	if cur < len(plan.Payload.Steps) {
		plan.Payload.CurrentStep = cur + 1
		plan.Payload.Steps[cur].Status = planStepRunning
	}
}

// planProgressNumbers returns bounded (plan_step, plan_total) in 1..6.
func planProgressNumbers(plan *chatPlan) (int, int) {
	if plan == nil || len(plan.Payload.Steps) < planMinSteps {
		return 0, 0
	}
	total := len(plan.Payload.Steps)
	if total > planMaxSteps {
		total = planMaxSteps
	}
	step := plan.Payload.CurrentStep
	if step < 1 {
		step = 1
	}
	if step > total {
		step = total
	}
	return step, total
}
