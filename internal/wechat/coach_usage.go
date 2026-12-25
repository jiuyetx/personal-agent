package wechat

import (
	"fmt"
	"strings"
	"time"
)

// Only aggregate counters survive plan pruning. No messages, answers or
// free-form reasons are copied into the usage record.
type coachUsage struct {
	Shown, Selected, Approved, Rejected int
	Time, Topic, Other                  int
	ConfirmationSeconds                 int64
}

func (b *bot) usage() *coachUsage {
	if b.CoachUsage == nil {
		b.CoachUsage = make(map[string]*coachUsage)
	}
	if b.CoachUsage[b.Project] == nil {
		b.CoachUsage[b.Project] = &coachUsage{}
	}
	return b.CoachUsage[b.Project]
}

// The final chunk's acknowledgement and removal from the outbox are saved
// together. A failed or replaced chunk invalidates the entire presentation.
func (b *bot) recordCoachDelivery(d *delivery, at time.Time, sent bool) {
	if d.CoachID == "" {
		return
	}
	if !sent || d.Review == nil || d.Review.Project != b.Project {
		for i := range b.Pending {
			if b.Pending[i].CoachID == d.CoachID {
				b.Pending[i].CoachID = ""
			}
		}
		return
	}
	if !d.CoachLast {
		return
	}
	p, ok := b.CoachProposals[d.Review.Project]
	if !ok || p.Options[0].ID != d.CoachID || !p.ShownAt.IsZero() || at.Sub(p.Options[0].Created) >= 24*time.Hour {
		return
	}
	p.ShownAt = at
	b.CoachProposals[d.Review.Project] = p
	b.usage().Shown++
}

func isCoachSkip(line string) bool {
	args := strings.Fields(line)
	return len(args) >= 2 && args[0] == "/coach" && args[1] == "skip"
}

func (b *bot) skipCoach(line string, now time.Time) string {
	args := strings.Fields(line)
	if len(args) != 4 || (args[3] != "时间" && args[3] != "主题" && args[3] != "其他") {
		return "用法 /coach skip 草稿编号 时间|主题|其他"
	}
	p, ok := b.CoachProposals[b.Project]
	if !ok || p.Options[0].ID != args[2] || now.Sub(p.Options[0].Created) >= 24*time.Hour {
		return "当前项目没有可跳过的对应草稿。"
	}
	if !p.ShownAt.IsZero() {
		u := b.usage()
		switch args[3] {
		case "时间":
			u.Time++
		case "主题":
			u.Topic++
		case "其他":
			u.Other++
		}
	}
	delete(b.CoachProposals, b.Project)
	return "已跳过本次方案。"
}

func (b *bot) coachStats() string {
	u := b.CoachUsage[b.Project]
	if u == nil || u.Shown == 0 {
		return "当前项目暂无已送达的教练草稿，采纳率暂无数据。"
	}
	elapsed := "暂无数据"
	if u.Approved > 0 {
		elapsed = fmt.Sprintf("%.1f 秒", float64(u.ConfirmationSeconds)/float64(u.Approved))
	}
	return fmt.Sprintf("教练使用统计 · %s\n已送达 %d 份，已选择 %d 份，已确认 %d 份。\n采纳率 %s · 送达到确认平均 %s\n跳过原因 · 时间 %d，主题 %d，其他 %d。选后放弃 %d 份。",
		digestScope(b.Project), u.Shown, u.Selected, u.Approved, ratio(u.Approved, u.Shown), elapsed, u.Time, u.Topic, u.Other, u.Rejected)
}
