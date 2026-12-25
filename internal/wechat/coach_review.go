package wechat

import (
	"context"
	"fmt"
	"strings"
	"time"

	"personal-agent/internal/learning"
)

// Only the trial is stratified by topic and budget. The usage counters and
// retest windows are project-wide and cannot be joined to a trial vote.
func (b *bot) coachReview(ctx context.Context, scope learning.Scope, repo decisionReader, args []string, at time.Time) (string, error) {
	// Ignore an expired pair without changing the user's trial on a read.
	var trial projectTrial
	if saved := b.Trials[scope.Project]; saved != nil {
		trial = *saved
		if trial.Active.expired(at) {
			trial.Active = nil
		}
	}
	key, ok := trial.groupKey(args)
	if !ok {
		return "用法 /coach review [主题 分钟]。主题和分钟只筛选配对试用。", nil
	}
	summary, err := b.retestSummary(ctx, scope, repo, at)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	fmt.Fprintf(&out, "学习复盘 · %s\n", digestScope(scope.Project))
	trial.writeOverview(&out, key)
	fmt.Fprintln(&out, "\n正式采纳 · 项目累计")
	u := b.CoachUsage[scope.Project]
	if u == nil || u.Shown == 0 {
		fmt.Fprintln(&out, "暂无已送达的教练草稿，采纳率暂无数据。")
	} else {
		fmt.Fprintf(&out, "送达 %d 份，选择 %d 份，确认 %d 份。采纳率 %s。\n", u.Shown, u.Selected, u.Approved, ratio(u.Approved, u.Shown))
	}
	fmt.Fprintln(&out, "\n七天复测 · 项目累计，仅统计已结束窗口")
	fmt.Fprintf(&out, "应测 %d 项，缺测 %d 项，待复核 %d 项。\n覆盖率 %s · 通过率 %s。\n",
		summary.Eligible, summary.Missing, summary.Pending, ratio(summary.Covered, summary.Eligible), ratio(summary.Passed, summary.Covered))
	if summary.Covered > 0 {
		fmt.Fprintf(&out, "前后判定可核对 %d/%d 项", summary.Paired, summary.Covered)
		if summary.Paired > 0 {
			fmt.Fprintf(&out, "，未通过→通过 %d 项，通过→未通过 %d 项", summary.Improved, summary.Regressed)
		}
		fmt.Fprintln(&out, "。")
	}
	if summary.Unclosed > 0 {
		fmt.Fprintf(&out, "另有 %d 项复测窗口尚未结束，暂不计入。可发 /retest 查看。\n", summary.Unclosed)
	}
	fmt.Fprint(&out, "\n试用意向不计入正式采纳。复测变化无法单独证明教练的效果。")
	return out.String(), nil
}

func (s projectTrial) writeOverview(out *strings.Builder, key string) {
	if key == "" {
		fmt.Fprintln(out, "暂无完整配对。发 /trial guide 开始 Go 并发试用。")
		return
	}
	g := s.Groups[key]
	fmt.Fprintf(out, "配对试用 · %s · 完整配对 %d 组\n", key, g.Pairs)
	if key == newGuidePair(time.Time{}).key() && s.GuidePairs > 0 {
		fmt.Fprintf(out, "其中 Go 并发引导已完成 %d/%d 组。\n", s.GuidePairs, len(guideTasks))
	}
	if s.Active != nil && s.Active.key() == key {
		fmt.Fprintln(out, "进行中的一组未计入，可发 /trial stats 查看。")
	}
	if g.Pairs == 0 {
		fmt.Fprintln(out, "暂无完整配对。")
		return
	}
	fmt.Fprintf(out, "采用意向 · 原推荐 %s，教练 %s。\n", ratio(g.Baseline.Accepted, g.Pairs), ratio(g.Coach.Accepted, g.Pairs))
	fmt.Fprintln(out, g.effectSummary())
	fmt.Fprintln(out, trialOrderSummary(g.Comparison.recentPairs()))
}
