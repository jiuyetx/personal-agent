package wechat

import (
	"fmt"
	"strings"
)

type trialResult struct {
	Baseline, Coach trialFeedback
	CoachFirst      bool
}

const recentTrialLimit = 5

// W13 snapshots contain totals alone. Keep a separate denominator for
// outcomes that depend on seeing both decisions in the same pair.
type trialComparison struct {
	Count, CoachFaster, BaselineFaster int
	CoachOnly, BaselineOnly, Both      int
	Recent                             []trialResult
}

func (f trialFeedback) accepted() bool {
	return f.Choice == "采用" || f.Choice == "a" || f.Choice == "b"
}

func (c trialComparison) recentPairs() []trialResult {
	return c.Recent[max(0, len(c.Recent)-recentTrialLimit):]
}

func (g *trialGroup) add(r trialResult) {
	g.Pairs++
	g.Baseline.add(r.Baseline)
	g.Coach.add(r.Coach)
	c := &g.Comparison
	c.Count++
	switch {
	case r.Coach.Seconds < r.Baseline.Seconds:
		c.CoachFaster++
	case r.Coach.Seconds > r.Baseline.Seconds:
		c.BaselineFaster++
	}
	switch {
	case r.Coach.accepted() && r.Baseline.accepted():
		c.Both++
	case r.Coach.accepted():
		c.CoachOnly++
	case r.Baseline.accepted():
		c.BaselineOnly++
	}
	c.Recent = append(c.Recent, r)
	c.Recent = c.recentPairs()
}

func (g trialGroup) effectSummary() string {
	if g.Pairs == 0 {
		return "暂无完整配对。"
	}
	return fmt.Sprintf("教练相对原推荐 · 平均决策用时差 %+.1f 秒 · 采用意向差 %+.1f 个百分点",
		float64(g.Coach.Seconds-g.Baseline.Seconds)/float64(g.Pairs),
		100*float64(g.Coach.Accepted-g.Baseline.Accepted)/float64(g.Pairs))
}

// Order is recoverable only for retained pairs. A faster first decision can
// belong to either arm, so do not use the lifetime arm counters here.
func trialOrderSummary(recent []trialResult) string {
	n := len(recent)
	if n == 0 {
		return "暂无配对明细，无法比较先后顺序。"
	}
	var firstFaster, secondFaster, coachFirst int
	for _, r := range recent {
		first, second := r.Baseline.Seconds, r.Coach.Seconds
		if r.CoachFirst {
			coachFirst++
			first, second = second, first
		}
		switch {
		case first < second:
			firstFaster++
		case first > second:
			secondFaster++
		}
	}
	hint := "用时也受任务难度和熟悉程度影响。"
	switch {
	case coachFirst == 0 || coachFirst == n:
		hint = "目前只有一种顺序，建议交换顺序再观察。"
	case firstFaster == n:
		hint = "两种顺序下都是先看的更快，可能有顺序影响。"
	case secondFaster == n:
		hint = "两种顺序下都是后看的更快，可能有顺序影响。"
	}
	return fmt.Sprintf("最近 %d 组 · 先看更快 %d 组，后看更快 %d 组，用时相同 %d 组。%s",
		n, firstFaster, secondFaster, n-firstFaster-secondFaster, hint)
}

func (s *projectTrial) review(args []string) string {
	key, ok := s.groupKey(args)
	if !ok {
		return "用法 /trial review [主题 分钟]"
	}
	g := s.Groups[key]
	if g.Pairs == 0 {
		return "当前项目该范围暂无完整配对。完成两轮反馈后可用 /trial review 复盘。"
	}
	var out strings.Builder
	fmt.Fprintf(&out, "配对复盘 · %s · 共 %d 组\n", key, g.Pairs)
	fmt.Fprintln(&out, g.effectSummary())
	fmt.Fprintf(&out, "累计跳过 · 原推荐 时间 %d，主题 %d，其他 %d\n学习教练 时间 %d，主题 %d，其他 %d\n",
		g.Baseline.Time, g.Baseline.Topic, g.Baseline.Other, g.Coach.Time, g.Coach.Topic, g.Coach.Other)
	c := g.Comparison
	if c.Count < g.Pairs {
		fmt.Fprintf(&out, "早期 %d 组只有累计值，逐组比较覆盖 %d/%d 组。\n", g.Pairs-c.Count, c.Count, g.Pairs)
	}
	if c.Count > 0 {
		fmt.Fprintf(&out, "决策更快 · 教练 %d 组，原推荐 %d 组，用时相同 %d 组\n",
			c.CoachFaster, c.BaselineFaster, c.Count-c.CoachFaster-c.BaselineFaster)
		fmt.Fprintf(&out, "采用意向 · 仅教练 %d 组，仅原推荐 %d 组，双方 %d 组，均跳过 %d 组\n",
			c.CoachOnly, c.BaselineOnly, c.Both, c.Count-c.CoachOnly-c.BaselineOnly-c.Both)
	}
	recent := c.recentPairs()
	fmt.Fprintln(&out, trialOrderSummary(recent))
	if len(recent) > 0 {
		fmt.Fprintln(&out, "最近配对 · 原推荐 / 教练 · 用时与反馈")
	}
	for i := len(recent) - 1; i >= 0; i-- {
		r := recent[i]
		first := "原推荐"
		if r.CoachFirst {
			first = "教练"
		}
		fmt.Fprintf(&out, "#%d %s先 · %d 秒 %s / %d 秒 %s\n",
			g.Pairs-len(recent)+i+1, first, r.Baseline.Seconds, r.Baseline.Choice, r.Coach.Seconds, r.Coach.Choice)
	}
	fmt.Fprint(&out, "基于自报决策时间和采用意向。学习效果请结合 /retest 查看。")
	return out.String()
}
