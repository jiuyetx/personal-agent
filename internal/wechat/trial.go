package wechat

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"personal-agent/internal/analytics"
	"personal-agent/internal/diagnosis"
	"personal-agent/internal/learning"
	"personal-agent/internal/planner"
)

const trialHelp = "试用对照 · /trial guide 开始或继续 Go 并发两组试用（每项 30 分钟）\n自选任务 · /trial start go 30 练习通道取消\n第一轮反馈后 /trial next 练习超时处理\n/trial stats 查看结果，/trial review 复盘配对，/trial stop 结束未完成的配对。"

type trialFeedback struct {
	Seconds int
	Choice  string
}

type trialTotals struct {
	Accepted, Seconds, Time, Topic, Other int
}

func (t *trialTotals) add(f trialFeedback) {
	t.Seconds += f.Seconds
	switch f.Choice {
	case "时间":
		t.Time++
	case "主题":
		t.Topic++
	case "其他":
		t.Other++
	default:
		t.Accepted++
	}
}

type trialGroup struct {
	Pairs           int
	Baseline, Coach trialTotals
	Comparison      trialComparison
}

type trialPair struct {
	Guided    bool `json:",omitempty"`
	Topic     string
	Minutes   int
	Started   time.Time
	CurrentID string
	Delivered bool
	First     trialFeedback
}

func (p *trialPair) expired(at time.Time) bool {
	return p != nil && at.Sub(p.Started) >= 24*time.Hour
}

func (p trialPair) key() string {
	return fmt.Sprintf("%s · %d 分钟", p.Topic, p.Minutes)
}

type projectTrial struct {
	GuidePairs int        `json:",omitempty"`
	Active     *trialPair `json:",omitempty"`
	Groups     map[string]trialGroup
	Last       string
}

// Starting order alternates only after a complete pair. An abandoned or
// partially delivered pair cannot change either arm's denominator.
func (p trialPair) baseline(g trialGroup) bool {
	return (g.Pairs%2 == 0) == (p.First.Seconds == 0)
}

func (b *bot) runTrial(ctx context.Context, line, token string, at time.Time) {
	args := strings.Fields(line)
	if b.db == nil {
		b.queue("试用对照需要 PostgreSQL 学习仓储。", token)
		return
	}
	if len(args) < 2 {
		b.queue(trialHelp, token)
		return
	}
	session := b.Trials[b.Project]
	if session == nil {
		session = &projectTrial{Groups: make(map[string]trialGroup)}
	}
	if session.Active.expired(at) {
		session.Active = nil
	}
	guard := &reviewCitationGuard{Project: b.Project}
	switch args[1] {
	case "stats":
		b.queueGuarded(session.stats(args[2:]), token, guard)
	case "review":
		b.queueGuarded(session.review(args[2:]), token, guard)
	case "stop":
		if len(args) != 2 {
			b.queue(trialHelp, token)
			return
		}
		session.Active = nil
		b.queue("已结束当前试用，统计仅保留完整配对。", token)
	case "vote":
		b.queueGuarded(session.vote(args), token, guard)
	case "guide":
		if len(args) != 2 {
			b.queue(trialHelp, token)
			return
		}
		b.guideTrial(ctx, session, token, at)
	case "start", "next":
		b.manualTrial(ctx, session, args, token, at)
	default:
		b.queue(trialHelp, token)
	}
}

func trialTopic(label, budget string) (string, int, bool) {
	topic, ok := analytics.Topic(label)
	minutes, err := strconv.Atoi(budget)
	return topic, minutes, ok && err == nil && minutes >= diagnosis.MinMinutes && minutes <= diagnosis.MaxMinutes
}

func (b *bot) manualTrial(ctx context.Context, session *projectTrial, args []string, token string, at time.Time) {
	var p trialPair
	tail := args[2:]
	if args[1] == "start" {
		if session.Active != nil {
			b.queue("当前项目有未完成配对。发 /trial stats 查看进度，或 /trial stop 结束。", token)
			return
		}
		if len(tail) < 3 {
			b.queue(trialHelp, token)
			return
		}
		topic, minutes, ok := trialTopic(tail[0], tail[1])
		if !ok {
			b.queue("请输入主题代号和 10–120 分钟预算。", token)
			return
		}
		p = trialPair{Topic: topic, Minutes: minutes, Started: at}
		tail = tail[2:]
	} else {
		if session.Active != nil && session.Active.Guided {
			b.queue("当前是 Go 并发引导试用，请发 /trial guide 继续，或 /trial stop 结束。", token)
			return
		}
		if session.Active == nil || session.Active.First.Seconds == 0 || session.Active.CurrentID != "" {
			b.queue("请先完成第一轮反馈。发 /trial stats 查看进度。", token)
			return
		}
		p = *session.Active
	}
	task := strings.Join(tail, " ")
	if task == "" || len([]rune(task)) > 80 || strings.ContainsFunc(task, unicode.IsControl) {
		b.queue("请填写 1–80 字的学习任务。", token)
		return
	}
	b.offerTrial(ctx, session, p, task, token, at)
}

func (p trialPair) votePrompt(g trialGroup) string {
	choices := "采用"
	if !p.baseline(g) {
		choices = "a|b"
	}
	return fmt.Sprintf("决定后填实际用时（1–3600 秒）\n/trial vote %s 秒数 %s|时间|主题|其他", p.CurrentID, choices)
}

func (b *bot) offerTrial(ctx context.Context, session *projectTrial, p trialPair, task, token string, at time.Time) {
	settings := b.CoachSettings[b.Project]
	if settings.Disabled {
		b.queue(coachDisabled, token)
		return
	}
	if !b.evaluationReady(ctx, b.Project, at) {
		b.queue(evaluationHeld, token)
		return
	}
	p.CurrentID = planner.NewRun(b.Project, at).ID
	p.Delivered = false
	mode := "原推荐"
	text := recommendTask(taskEntry{Step: planner.Step{Task: task, Minutes: p.Minutes}})
	if !p.baseline(session.Groups[p.key()]) {
		scope := learning.Scope{Owner: b.app.Session.ID, Project: b.Project}
		attempts, err := b.db.RecentStudyAttempts(ctx, scope, at)
		if err != nil {
			b.queue("暂时无法核对测验记录，请稍后重试。", token)
			return
		}
		var relevant []diagnosis.Attempt
		for _, a := range attempts {
			if a.Topic == p.Topic {
				relevant = append(relevant, a)
			}
		}
		mode = "学习教练"
		rec := diagnosis.Recommend(p.Minutes, []diagnosis.Task{{Text: task, Minutes: p.Minutes}}, relevant, true)
		text = rec.Display()
	}
	reply := fmt.Sprintf("试用 · %s · %s\n%s\n%s", p.key(), mode, text, p.votePrompt(session.Groups[p.key()]))
	if p.Guided {
		reply = session.guideLabel(p) + "\n" + reply
	}
	// Keep the preview in one outbox entry so a single acknowledgement
	// covers the entire decision, including its feedback identifier.
	if len([]rune(reply)) > 1000 {
		b.queue("内容过长，请缩短任务描述。", token)
		return
	}
	if b.Trials == nil {
		b.Trials = make(map[string]*projectTrial)
	}
	b.Trials[b.Project] = session
	session.Active = &p
	b.queueGuarded(reply, token, &reviewCitationGuard{Project: b.Project, Evaluation: true, CoachEpoch: &settings.Epoch})
	b.Pending[len(b.Pending)-1].TrialID = p.CurrentID
}

func (b *bot) recordTrialDelivery(d *delivery, sent bool) {
	if d.TrialID == "" {
		return
	}
	for project, s := range b.Trials {
		p := s.Active
		if p == nil || p.CurrentID != d.TrialID {
			continue
		}
		if sent && d.Review != nil && d.Review.Project == project && b.Project == project {
			p.Delivered = true
		} else if p.First.Seconds == 0 {
			s.Active = nil
		} else {
			p.CurrentID = ""
		}
		return
	}
}

func (b *bot) checkTrial(d *delivery, at time.Time) {
	if d.TrialID == "" || d.Review == nil {
		return
	}
	s := b.Trials[d.Review.Project]
	if s == nil || s.Active == nil || s.Active.CurrentID != d.TrialID || s.Active.expired(at) {
		d.Text, d.Review = "试用已结束，请发送 /trial 开始新配对。", nil
	}
}

func (s *projectTrial) vote(args []string) string {
	p := s.Active
	if len(args) != 5 || p == nil || p.CurrentID == "" || p.CurrentID != args[2] || !p.Delivered {
		return "当前项目没有对应的已送达试用。请发 /trial stats 核对。"
	}
	seconds, err := strconv.Atoi(args[3])
	if err != nil || seconds < 1 || seconds > 3600 {
		return "请输入实际决策用时，范围为 1–3600 秒。"
	}
	choice := args[4]
	g := s.Groups[p.key()]
	baseline := p.baseline(g)
	if choice != "时间" && choice != "主题" && choice != "其他" {
		if baseline && choice != "采用" || !baseline && choice != "a" && choice != "b" {
			return "原推荐用「采用」，教练用 a 或 b。跳过可填时间、主题或其他。"
		}
	}
	f := trialFeedback{Seconds: seconds, Choice: choice}
	if p.First.Seconds == 0 {
		p.First, p.CurrentID, p.Delivered = f, "", false
		if p.Guided {
			return "已记录第一轮。请发 /trial guide 领取第二轮任务。"
		}
		return "已记录第一轮。请发 /trial next 同主题的另一项任务。"
	}
	result := trialResult{Baseline: p.First, Coach: f, CoachFirst: baseline}
	if baseline {
		result.Baseline, result.Coach = f, p.First
	}
	g.add(result)
	s.Last = p.key()
	s.Groups[s.Last] = g
	s.Active = nil
	reply := "已完成一组配对。\n" + s.stats(nil)
	if p.Guided {
		s.GuidePairs++
		if s.GuidePairs == len(guideTasks) {
			return reply + "\n" + guideComplete
		}
		return reply + "\n请发 /trial guide 开始下一组。"
	}
	return reply
}

func (s *projectTrial) groupKey(args []string) (string, bool) {
	if len(args) == 0 {
		if s.Active != nil {
			return s.Active.key(), true
		}
		return s.Last, true
	}
	if len(args) != 2 {
		return "", false
	}
	topic, minutes, ok := trialTopic(args[0], args[1])
	return (trialPair{Topic: topic, Minutes: minutes}).key(), ok
}

func (s *projectTrial) stats(args []string) string {
	key, ok := s.groupKey(args)
	if !ok {
		return "用法 /trial stats [主题 分钟]"
	}
	var out strings.Builder
	if p := s.Active; p != nil && p.key() == key {
		if p.Guided {
			fmt.Fprintln(&out, s.guideLabel(*p)+" · /trial guide 继续")
		}
		if p.CurrentID != "" {
			fmt.Fprintf(&out, "待反馈编号 %s\n", p.CurrentID)
		} else if !p.Guided {
			fmt.Fprintln(&out, "第一轮已记录，等待 /trial next 任务。")
		}
	}
	g := s.Groups[key]
	if g.Pairs == 0 {
		return out.String() + "当前项目该范围暂无完整配对。"
	}
	fmt.Fprintf(&out, "%s · 完整配对 %d 组\n", key, g.Pairs)
	for _, arm := range []struct {
		name   string
		totals trialTotals
	}{{"原推荐", g.Baseline}, {"学习教练", g.Coach}} {
		v := arm.totals
		fmt.Fprintf(&out, "%s · 采用 %s · 平均决策 %.1f 秒\n跳过 · 时间 %d，主题 %d，其他 %d\n",
			arm.name, ratio(v.Accepted, g.Pairs), float64(v.Seconds)/float64(g.Pairs), v.Time, v.Topic, v.Other)
	}
	return strings.TrimSpace(out.String())
}

// trialRoutes registers /trial commands after the seen mark.
func trialRoutes() []routeHandler {
	return []routeHandler{func(r *routeRequest) (bool, error) {
		if r.cmd != "/trial" {
			return false, nil
		}
		r.b.runTrial(r.ctx, r.line, r.in.Token, r.now)
		return true, r.b.save()
	}}
}
