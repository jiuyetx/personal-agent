package wechat

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTrialEffectSummary(t *testing.T) {
	if got := (trialGroup{}).effectSummary(); got != "暂无完整配对。" {
		t.Fatal(got)
	}
	g := trialGroup{
		Pairs:    3,
		Baseline: trialTotals{Seconds: 80, Accepted: 2},
		Coach:    trialTotals{Seconds: 76, Accepted: 1},
	}
	if got := g.effectSummary(); got != "教练相对原推荐 · 平均决策用时差 -1.3 秒 · 采用意向差 -33.3 个百分点" {
		t.Fatal(got)
	}
}

func TestTrialOrderSummary(t *testing.T) {
	pair := func(baseline, coach int, coachFirst bool) trialResult {
		return trialResult{
			Baseline:   trialFeedback{Seconds: baseline, Choice: "采用"},
			Coach:      trialFeedback{Seconds: coach, Choice: "a"},
			CoachFirst: coachFirst,
		}
	}
	for _, tc := range []struct {
		name         string
		recent       []trialResult
		counts, hint string
	}{
		{"missing", nil, "暂无配对明细", "无法比较先后顺序"},
		{"only baseline first", []trialResult{pair(10, 20, false)}, "先看更快 1 组，后看更快 0 组，用时相同 0 组", "只有一种顺序"},
		{"only coach first", []trialResult{pair(10, 20, true)}, "先看更快 0 组，后看更快 1 组，用时相同 0 组", "只有一种顺序"},
		{"first faster", []trialResult{pair(10, 20, false), pair(20, 10, true)}, "先看更快 2 组，后看更快 0 组，用时相同 0 组", "都是先看的更快，可能有顺序影响"},
		{"second faster", []trialResult{pair(20, 10, false), pair(10, 20, true)}, "先看更快 0 组，后看更快 2 组，用时相同 0 组", "都是后看的更快，可能有顺序影响"},
		{"mixed", []trialResult{pair(10, 20, true), pair(10, 20, false), pair(10, 10, true)}, "先看更快 1 组，后看更快 1 组，用时相同 1 组", "任务难度"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w11Expect(t, trialOrderSummary(tc.recent), tc.counts, tc.hint)
		})
	}
}

func TestTrialReviewReasonsAndOrderWindow(t *testing.T) {
	const key = "go · 30 分钟"
	g := trialGroup{
		Pairs:    2,
		Baseline: trialTotals{Seconds: 80, Time: 1, Other: 1},
		Coach:    trialTotals{Seconds: 90, Topic: 1, Accepted: 1},
	}
	s := projectTrial{Last: key, Groups: map[string]trialGroup{key: g}}
	got := s.review(nil)
	w11Expect(t, got, "原推荐 时间 1，主题 0，其他 1", "学习教练 时间 0，主题 1，其他 0", "暂无配对明细")
	if strings.Contains(got, "先看更快") || strings.Contains(got, "最近配对") {
		t.Fatal(got)
	}
	// The first new pair falls outside the window but its skips still count.
	g.add(trialResult{
		Baseline: trialFeedback{Seconds: 3600, Choice: "主题"},
		Coach:    trialFeedback{Seconds: 10, Choice: "其他"},
	})
	for i := range 5 {
		g.add(trialResult{
			Baseline:   trialFeedback{Seconds: 20, Choice: "采用"},
			Coach:      trialFeedback{Seconds: 20, Choice: "时间"},
			CoachFirst: i%2 == 0,
		})
	}
	s.Groups[key] = g
	got = s.review(nil)
	w11Expect(t, got, g.effectSummary(), "原推荐 时间 1，主题 1，其他 1", "学习教练 时间 5，主题 1，其他 1", "逐组比较覆盖 6/8", "最近 5 组 · 先看更快 0 组，后看更快 0 组，用时相同 5 组", "#8 教练先", "#4 教练先")
	if strings.Contains(got, "#3 ") || utf8.RuneCountInString(got) > 1000 {
		t.Fatal(got)
	}
}
