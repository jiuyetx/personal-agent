package wechat

import (
	"context"
	"fmt"
	"strings"
	"time"

	"personal-agent/internal/episode"
	"personal-agent/internal/workflow"
)

// Use current state for the next step, even when the matched event is old.
// This respects undo and carry without keeping a second mutable task ledger.
func (b *bot) taskEpisodes(q episode.Query, now time.Time, guard *reviewCitationGuard) []episode.Entry {
	if q.ChatsOnly || strings.HasPrefix(q.ID, "c") {
		return nil
	}
	var items []episode.Entry
	for i := range b.Plans {
		p := &b.Plans[i]
		if p.Project != b.Project || !trackable(p) || q.ID != "" && q.ID != "p"+p.ID {
			continue
		}
		e := episode.Entry{ID: "p" + p.ID, Kind: "计划", Title: p.Title}
		if q.InRange(p.Created) {
			e.At = p.Created
		}
		var moved, finished []string
		done := 0
		for j, step := range p.Steps {
			n := j + 1
			st := progressState(p, n)
			switch {
			case st.MovedTo != "":
				moved = append(moved, st.MovedTo)
			case !st.CompletedAt.IsZero():
				done++
				if q.InRange(st.CompletedAt) {
					if st.CompletedAt.After(e.At) {
						e.At = st.CompletedAt
					}
					finished = append(finished, step.Task)
				}
			case e.Next == "":
				e.Next = fmt.Sprintf("下一步 · %s（%d 分钟），完成后发送", step.Task, step.Minutes)
				e.Action = fmt.Sprintf("/done %s %d", p.ID, n)
			}
		}
		if e.At.IsZero() {
			continue
		}
		e.Progress = fmt.Sprintf("当前已完成 %d/%d", done, len(p.Steps))
		if len(finished) > 0 {
			e.Progress += " · 当时完成 " + strings.Join(finished, "、")
		}
		if len(moved) > 0 {
			e.Progress += fmt.Sprintf(" · 已顺延 %d 项", len(moved))
			if e.Next == "" {
				e.Next, e.Action, e.Closed = "查看顺延计划", "/progress "+moved[0], true
			}
		}
		if e.Next == "" {
			e.Next, e.Action, e.Closed = "已全部完成，查看记录", "/progress "+p.ID, true
		}
		if p.Archive != "" {
			e.Progress += " · " + p.Archive
		}
		if !q.Match(e) || !b.coachSourcesCurrent(p, now) {
			continue
		}
		guard.Sources = append(guard.Sources, p.CoachSources...)
		items = append(items, e)
	}
	// The timeline can read persisted checkpoints even when the background
	// task worker is not installed in this build.
	scope := workflow.Scope{Owner: b.app.Session.ID, Project: b.Project}
	_, commands := any(b).(interface {
		taskCommand([]string, workflow.Scope, time.Time) string
	})
	for _, r := range b.Workflows {
		if scope.Owner == "" || r.Scope != scope {
			continue
		}
		at := r.Updated
		if !q.InRange(at) {
			at = r.Created
		}
		for _, s := range r.Steps {
			if q.InRange(s.Finished) && (!q.InRange(at) || s.Finished.After(at)) {
				at = s.Finished
			}
		}
		if !q.InRange(at) {
			continue
		}
		next, action := "查看进度", "/task status "+r.ID
		if !commands {
			next, action = "此版本仅支持回顾后台任务。", ""
		} else if now.Before(r.Deadline) {
			switch r.Status {
			case workflow.Paused:
				next, action = "如需继续，发送", "/task resume "+r.ID
			case workflow.Failed:
				next, action = "重试失败步骤前请先核对状态", "/task status "+r.ID+"，确认后可发 /task retry "+r.ID
			}
		} else if r.Live() {
			next = "已到截止时间，请核对状态"
		}
		summary := strings.TrimSuffix(strings.TrimPrefix(flowSummary(r), r.ID+" · "), " · "+r.Input)
		items = append(items, episode.Entry{ID: "w" + r.ID, At: at, Kind: "后台任务", Title: r.Input, Progress: "当前 · " + summary, Next: next, Action: action, Closed: !r.Live() || !now.Before(r.Deadline)})
	}
	return items
}

func (b *bot) recallEpisode(ctx context.Context, id, line, token string, now time.Time) error {
	guard := &reviewCitationGuard{Project: b.Project, Episode: true}
	send := func(text string) error {
		b.queueGuarded(text, token, guard)
		return b.save()
	}
	q, err := episode.Parse(line, now)
	if err != nil {
		return send(err.Error())
	}
	b.app.Session.Project = b.Project
	msg, ref, err := b.app.Session.Recall(ctx, q, b.taskEpisodes(q, now, guard))
	if err != nil {
		return send("暂时无法读取历史，请稍后重试。")
	}
	if ref == "" {
		return send(msg)
	}
	line = "/resume " + ref
	if q.Prompt != "" {
		line += " | " + q.Prompt
	}
	if b.cloud == nil {
		return send(b.continueEpisode(ctx, line))
	}
	b.Jobs = append(b.Jobs, job{Trace: enqueueTrace(ctx), ID: id, Line: line, Project: b.Project, Token: token, Created: now})
	if err = b.save(); err != nil {
		return err
	}
	return b.cloud.publish(ctx, id)
}

func (b *bot) continueEpisode(ctx context.Context, line string) string {
	q, err := episode.Parse(line, time.Now())
	if err != nil || !q.Resume || !strings.HasPrefix(q.ID, "c") {
		return "请用 /episodes 重新选择对话。"
	}
	sub, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	result, err := b.app.Session.Continue(sub, q.ID, q.Prompt)
	if err != nil {
		return "本次续写未能确认完成，请先查看 /history。"
	}
	return result
}

// episodeRoutes recalls rewritten episode commands after the seen mark.
func episodeRoutes() []routeHandler {
	return []routeHandler{func(r *routeRequest) (bool, error) {
		if !r.episode {
			return false, nil
		}
		return true, r.b.recallEpisode(r.ctx, r.id, r.line, r.in.Token, r.now)
	}}
}
