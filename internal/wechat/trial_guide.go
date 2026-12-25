package wechat

import (
	"context"
	"fmt"
	"time"
)

var guideTasks = [...][2]string{
	{"练习通道取消，写出下游停止接收时如何让阻塞发送退出", "练习上下文超时，写出 HTTP 请求超时后如何释放资源"},
	{"练习取消信号，说明父请求取消时如何让工作协程退出", "练习传递请求，说明如何把调用方的截止时间传给下游"},
}

const guideComplete = "Go 并发引导两组已完成。发 /coach review go 30 查看总览，或发 /trial review go 30 查看同范围全部配对的统计。"

func newGuidePair(at time.Time) trialPair {
	return trialPair{Guided: true, Topic: "go", Minutes: 30, Started: at}
}

func (s *projectTrial) guideLabel(p trialPair) string {
	round := 1
	if p.First.Seconds != 0 {
		round = 2
	}
	return fmt.Sprintf("Go 并发引导 · 第 %d 组，第 %d 轮", s.GuidePairs+1, round)
}

// GuidePairs tracks only completed guided pairs. Manual trials still share
// the same scope's alternating order and contribute to its overall review.
func (b *bot) guideTrial(ctx context.Context, s *projectTrial, token string, at time.Time) {
	guard := &reviewCitationGuard{Project: b.Project}
	if s.GuidePairs >= len(guideTasks) {
		b.queueGuarded(guideComplete, token, guard)
		return
	}
	tasks := guideTasks[s.GuidePairs]
	if s.Active == nil {
		b.offerTrial(ctx, s, newGuidePair(at), tasks[0], token, at)
		return
	}
	p := *s.Active
	if !p.Guided {
		b.queueGuarded("当前项目有未完成的自选配对。发 /trial stats 查看进度，或 /trial stop 结束。", token, guard)
		return
	}
	if p.CurrentID != "" {
		reply := "本轮正在发送，请等待原消息送达。"
		if p.Delivered {
			reply = p.votePrompt(s.Groups[p.key()])
		}
		// This reminder must never mark the original preview as delivered.
		b.queueGuarded(s.guideLabel(p)+"\n"+reply, token, guard)
		return
	}
	b.offerTrial(ctx, s, p, tasks[1], token, at)
}
