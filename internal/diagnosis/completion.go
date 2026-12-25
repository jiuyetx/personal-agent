// Package diagnosis separates measured progress from scheduling decisions.
package diagnosis

import (
	"cmp"
	"fmt"
	"iter"
	"math"
	"slices"
	"strings"
	"time"

	"personal-agent/internal/analytics"
	"personal-agent/internal/learning"
)

type Counts struct {
	Completed, Due int
}

func (c Counts) rate() float64 {
	return float64(c.Completed) / float64(c.Due)
}

func (c Counts) display() string {
	if c.Due == 0 {
		return "无到期样本"
	}
	return fmt.Sprintf("%d/%d（%.2f%%）", c.Completed, c.Due, 100*c.rate())
}

// Contributions are in percentage points. Entry and Exit retain their signs.
type Contributions struct {
	Within, Mix, Entry, Exit float64
}

func (c Contributions) Total() float64 { return c.Within + c.Mix + c.Entry + c.Exit }

type Topic struct {
	Name          string
	Previous, Now Counts
	Contributions
}

type Comparison struct {
	At, Week      time.Time
	Previous, Now Counts
	Topics        []Topic
	Contributions
}

func (r Comparison) Comparable() bool { return r.Previous.Due > 0 && r.Now.Due > 0 }

// Compare mirrors the learning report's original-deadline cohort. Both groups
// use completions known at the same observation time, including late completions.
func Compare(steps iter.Seq[learning.StepState], at time.Time) Comparison {
	week := learning.WeekStart(at)
	r := Comparison{At: at.In(week.Location()), Week: week}
	previous, end := week.AddDate(0, 0, -7), week.AddDate(0, 0, 7)
	byTopic := make(map[string]*Topic)
	for step := range steps {
		if step.Imported || !step.DueIn(previous, end, at) {
			continue
		}
		label, ok := analytics.Topic(step.Topic)
		if !ok {
			label = analytics.Untagged
		}
		t := byTopic[label]
		if t == nil {
			t = &Topic{Name: label}
			byTopic[label] = t
		}
		topic, total := &t.Previous, &r.Previous
		if step.OriginalDeadline.After(week) {
			topic, total = &t.Now, &r.Now
		}
		topic.Due++
		total.Due++
		if !step.CompletedAt.IsZero() {
			topic.Completed++
			total.Completed++
		}
	}
	for _, t := range byTopic {
		if r.Comparable() {
			before := float64(t.Previous.Due) / float64(r.Previous.Due)
			after := float64(t.Now.Due) / float64(r.Now.Due)
			switch {
			case t.Previous.Due == 0:
				t.Entry = 100 * after * t.Now.rate()
			case t.Now.Due == 0:
				t.Exit = -100 * before * t.Previous.rate()
			default:
				t.Within = 100 * before * (t.Now.rate() - t.Previous.rate())
				t.Mix = 100 * (after - before) * t.Now.rate()
			}
		}
		r.Topics = append(r.Topics, *t)
	}
	slices.SortFunc(r.Topics, func(a, b Topic) int {
		return cmp.Or(cmp.Compare(math.Abs(b.Total()), math.Abs(a.Total())), strings.Compare(a.Name, b.Name))
	})
	for _, t := range r.Topics {
		r.Within += t.Within
		r.Mix += t.Mix
		r.Entry += t.Entry
		r.Exit += t.Exit
	}
	return r
}

func (r Comparison) Display() string {
	var out strings.Builder
	fmt.Fprintf(&out, "事实 · 上周 %s，本周截至 %s %s\n",
		r.Previous.display(), r.At.Format("01-02 15:04"), r.Now.display())
	if !r.Comparable() {
		fmt.Fprintln(&out, "至少一周没有到期样本，暂不计算变化贡献。")
		return strings.TrimSpace(out.String())
	}
	fmt.Fprintf(&out, "变化 %+.2f 个百分点 · 组内 %+.2f · 结构 %+.2f · 新增 %+.2f · 退出 %+.2f\n",
		100*(r.Now.rate()-r.Previous.rate()), r.Within, r.Mix, r.Entry, r.Exit)
	const maxShown = 6
	for _, t := range r.Topics[:min(maxShown, len(r.Topics))] {
		fmt.Fprintf(&out, "- %s %d/%d → %d/%d · %+.2f 个百分点",
			t.Name, t.Previous.Completed, t.Previous.Due, t.Now.Completed, t.Now.Due, t.Total())
		switch {
		case t.Previous.Due == 0:
			fmt.Fprintln(&out, "（新增）")
		case t.Now.Due == 0:
			fmt.Fprintln(&out, "（退出）")
		default:
			fmt.Fprintf(&out, "（组内 %+.2f，结构 %+.2f）\n", t.Within, t.Mix)
		}
	}
	if remaining := len(r.Topics) - maxShown; remaining > 0 {
		fmt.Fprintf(&out, "另有 %d 个主题计入合计。\n", remaining)
	}
	return strings.TrimSpace(out.String())
}
