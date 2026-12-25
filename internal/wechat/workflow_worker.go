package wechat

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"personal-agent/internal/knowledge"
	"personal-agent/internal/observe"
	"personal-agent/internal/policy"
	"personal-agent/internal/workflow"
)

// Jobs contain values only. Workers cannot mutate the bot, approve tools,
// execute user-supplied commands or send notifications directly.
type flowJob struct {
	claim workflow.Claim
	owner string
	run   workflow.Run
}
type flowReply struct {
	started, ended time.Time
	claim          workflow.Claim
	result         workflow.Result
	decision       policy.Decision
	text           string
	refs           []knowledge.Revision
}

func (b *bot) flowNotice(r *workflow.Run, text string, refs []knowledge.Revision) {
	if text == "" {
		return
	}
	start := len(b.Pending)
	prefix := "后台任务 " + r.ID + "\n"
	if b.Project != r.Scope.Project {
		b.queue(prefix+"原项目有任务进展，请切回原项目使用 /task status "+r.ID+" 查看。", b.Token)
	} else {
		b.queueGuarded(prefix+text, b.Token, &reviewCitationGuard{Project: r.Scope.Project, Sources: refs})
	}
	b.attachTrace(start, r.Trace)
	for i := start; i < len(b.Pending); i++ {
		b.Pending[i].WorkflowID = r.ID
	}
}

func (b *bot) flowFailure(r *workflow.Run) {
	if r.Status == workflow.Expired {
		b.flowNotice(r, "已到截止时间，任务已停止。", nil)
		return
	}
	reason := "多次尝试未成功，请检查笔记索引。"
	for _, s := range r.Steps {
		switch s.Code {
		case workflow.NoData:
			reason = "当前项目没有匹配的授权笔记。"
		case workflow.Changed:
			reason = "资料已变化或失效，建议新建复习任务。"
		case workflow.Invalid:
			reason = "任务格式不再受支持。"
		}
	}
	b.flowNotice(r, reason+"\n从失败步骤重试 /task retry "+r.ID+"\n取消 /task cancel "+r.ID, nil)
}

// Recover leases and claim at most one due step in the same persisted update.
// Never execute the returned job when persisting its claim failed.
func (b *bot) claimWorkflow(ctx context.Context, now time.Time) (flowJob, error) {
	owner := b.flowScope().Owner
	ready := false
	for _, r := range b.Workflows {
		if r.Scope.Owner == owner && r.Due(now) {
			ready = true
			break
		}
	}
	if !ready || owner == "" {
		return flowJob{}, nil
	}
	var job flowJob
	err := b.changeWorkflow(ctx, "", func(d *bot) bool {
		job = flowJob{}
		changed := false
		for i := range d.Workflows {
			r := &d.Workflows[i]
			if r.Scope.Owner != owner || !r.Due(now) {
				continue
			}
			previous := r.Updated
			if r.Recover(now) {
				name := "workflow.timeout"
				if r.Status == workflow.Expired {
					name = "workflow.expire"
				}
				workflowMark(ctx, r, name, previous, now, errors.New("expired"), 0)
				previous = now
				changed = true
				if r.Status == workflow.Failed || r.Status == workflow.Expired {
					d.flowFailure(r)
				}
			}
			if job.claim.ID != "" {
				continue
			}
			if c, ok := r.Claim(now); ok {
				workflowMark(ctx, r, "workflow.wait", previous, now, nil, 0)
				job = flowJob{claim: c, owner: owner, run: r.Snapshot()}
				changed = true
			}
		}
		return changed
	})
	if err != nil {
		return flowJob{}, err
	}
	return job, nil
}

func (b *bot) finishWorkflow(ctx context.Context, v flowReply, now time.Time) error {
	if v.claim.Scope.Owner != b.flowScope().Owner {
		return nil
	}
	return b.changeWorkflow(ctx, "", func(d *bot) bool {
		r := d.flowByID(v.claim.Scope, v.claim.ID)
		if r == nil || !r.Finish(v.claim, v.result, now) {
			return false
		}
		s := r.Steps[v.claim.Step]
		var stepErr error
		if s.Code != workflow.Success && s.Code != workflow.Unchanged {
			stepErr = errors.New("workflow step failed")
		}
		workflowMark(ctx, r, "workflow."+s.Name, v.started, v.ended, stepErr, len(v.refs))
		if trace := r.Trace; trace != nil && observe.Enabled(ctx) && policy.ValidRecord(v.decision) {
			if len(trace.Decisions) >= 32 {
				trace.Decisions = trace.Decisions[len(trace.Decisions)-31:]
			}
			trace.Decisions = append(trace.Decisions, observe.Decision{Decision: v.decision, Offset: max(0, v.started.Sub(trace.Start).Microseconds())})
		}
		switch {
		case r.Status == workflow.Failed:
			d.flowFailure(r)
		case v.result.Code == workflow.Success:
			d.flowNotice(r, v.text, v.refs)
		}
		return true
	})
}

// Notifications contain bounded excerpts only and carry exact source versions
// for the existing pre-send authorization check. Checkpoints contain no prose.
func runFlowStep(ctx context.Context, index knowledge.Index, job flowJob, at time.Time) (reply flowReply) {
	reply.started, reply.claim = time.Now(), job.claim
	dispatch := flowDispatch{index: index, owner: job.owner, at: at}
	// Merge this decision only if the storage transaction still owns the claim.
	ctx = policy.WithRecorder(ctx, func(d policy.Decision) { reply.decision = d })
	reply.result = dispatch.executor().ExecuteAt(ctx, job.run, job.claim, at)
	if reply.result.Code == workflow.Success {
		reply.refs, reply.text = dispatch.refs, dispatch.text
	}
	reply.ended = time.Now()
	return reply
}

// One instance per dispatch. Only opaque versions enter the persisted Run.
// Text and references flow back to the host for atomic guarded notification.
type flowDispatch struct {
	index knowledge.Index
	owner string
	at    time.Time
	text  string
	refs  []knowledge.Revision
}

type materials struct {
	hits    []knowledge.Hit
	version string
}

func (d *flowDispatch) executor() *workflow.Executor {
	e := workflow.NewExecutor()
	register := func(kind, name string, step func(workflow.Job, materials) workflow.Result) {
		err := e.Register(kind, name, func(ctx context.Context, j workflow.Job) workflow.Result {
			decision := policy.Evaluate(ctx, policy.Request{Channel: policy.Personal, Subject: d.owner, Owner: j.Claim.Scope.Owner, Tool: "workflow.search", Risk: policy.Read, Mode: policy.On})
			if decision.Effect != policy.Allow {
				return workflow.Result{Code: workflow.Invalid}
			}
			items, code := d.search(ctx, j)
			if code != workflow.Success {
				return workflow.Result{Code: code}
			}
			return step(j, items)
		}, nil)
		if err != nil {
			panic(err)
		} // static registration error
	}
	register("watch", "baseline", func(_ workflow.Job, m materials) workflow.Result {
		d.text = fmt.Sprintf("已记录 %d 条匹配结果的版本（最多 3 条）。有变化时通知你。", len(m.hits))
		return workflow.Result{Code: workflow.Success, Checkpoint: m.version}
	})
	register("watch", "compare", func(j workflow.Job, m materials) workflow.Result {
		if m.version == j.Steps[0].Checkpoint {
			return workflow.Result{Code: workflow.Unchanged, PollAfter: j.Step.Delay}
		}
		d.text = "匹配结果已变化，监控完成。"
		if len(m.hits) == 0 {
			d.text += "当前没有可用的匹配笔记。"
		}
		d.text += flowExcerpts(m.hits, false)
		return workflow.Result{Code: workflow.Success}
	})
	register("review", "select", func(_ workflow.Job, m materials) workflow.Result {
		if len(m.hits) == 0 {
			return workflow.Result{Code: workflow.NoData}
		}
		d.text = "请先阅读以下材料，计时结束后会提醒你闭卷回忆。" + flowExcerpts(m.hits, true)
		return workflow.Result{Code: workflow.Success, Checkpoint: m.version}
	})
	prompt := func(text string, detail bool) func(workflow.Job, materials) workflow.Result {
		return func(j workflow.Job, m materials) workflow.Result {
			if len(m.hits) == 0 || m.version != j.Steps[0].Checkpoint {
				return workflow.Result{Code: workflow.Changed}
			}
			d.text = text + flowExcerpts(m.hits, detail)
			return workflow.Result{Code: workflow.Success}
		}
	}
	register("review", "recall", prompt("请合上笔记，用自己的话复述每篇材料的要点，并举一个例子。两分钟后发送核对摘录。", false))
	register("review", "verify", prompt("复习流程已完成。请对照原文核对遗漏之处。", true))
	return e
}

func (d *flowDispatch) search(ctx context.Context, j workflow.Job) (materials, workflow.Code) {
	if ctx.Err() != nil {
		return materials{}, workflow.Timeout
	}
	hits, refs, err := d.index.SearchProjectAt(j.Input, j.Claim.Scope.Project, 3, d.at)
	if ctx.Err() != nil {
		return materials{}, workflow.Timeout
	}
	if err != nil || len(hits) != len(refs) {
		return materials{}, workflow.Unavailable
	}
	for i, h := range hits {
		if h.Project != j.Claim.Scope.Project || h.ID != refs[i].ID || refs[i].Fingerprint == "" {
			return materials{}, workflow.Invalid
		}
	}
	raw, _ := json.Marshal(refs)
	d.refs = refs
	return materials{hits: hits, version: fmt.Sprintf("%x", sha256.Sum256(raw))}, workflow.Success
}

func flowExcerpts(hits []knowledge.Hit, detail bool) string {
	clip := func(value string, n int) string {
		value = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
				return ' '
			}
			return r
		}, value)
		chars := []rune(strings.Join(strings.Fields(value), " "))
		return string(chars[:min(n, len(chars))])
	}
	var text strings.Builder
	for _, h := range hits {
		fmt.Fprintf(&text, "\n• %s", clip(h.Title, 64))
		if detail {
			fmt.Fprintf(&text, "\n  %s", clip(h.Snippet, 180))
		}
	}
	return text.String()
}

type flowWorkers struct {
	done chan flowReply
	live map[workflow.Claim]context.CancelFunc
}

func newFlowWorkers() *flowWorkers {
	return &flowWorkers{done: make(chan flowReply, 2), live: make(map[workflow.Claim]context.CancelFunc)}
}

func (w *flowWorkers) stop(c workflow.Claim) {
	if cancel, ok := w.live[c]; ok {
		cancel()
		delete(w.live, c)
	}
}

func (w *flowWorkers) advance(ctx context.Context, b *bot, now time.Time) error {
	for c := range w.live {
		r := b.flowByID(c.Scope, c.ID)
		if r == nil || !r.Owns(c) || !now.Before(r.Steps[c.Step].LeaseUntil) || !now.Before(r.Deadline) {
			w.stop(c)
		}
	}
	for len(w.live) < cap(w.done) {
		job, err := b.claimWorkflow(ctx, now)
		if err != nil {
			return err
		}
		if job.claim.ID == "" {
			break
		}
		index := b.app.Index
		sub, cancel := context.WithTimeout(ctx, workflow.Lease)
		w.live[job.claim] = cancel
		go func() {
			v := runFlowStep(sub, index, job, now)
			select {
			case w.done <- v:
			case <-sub.Done():
			}
		}()
	}
	return nil
}
