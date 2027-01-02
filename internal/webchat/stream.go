package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

func wantsStream(accept string) bool {
	for _, item := range strings.Split(accept, ",") {
		media, params, err := mime.ParseMediaType(item)
		if err != nil || media != "text/event-stream" {
			continue
		}
		if params["q"] == "" {
			return true
		}
		if q, err := strconv.ParseFloat(params["q"], 64); err == nil && q > 0 && q <= 1 {
			return true
		}
	}
	return false
}

// Progress belongs to a single streaming request. The request goroutine
// increments step for each status, starting at 1 (received), including each
// model attempt, each executed tool and the first answer. No status follows
// answering, even if commit generates suggestions with another model call.
type progressKey struct{}

type streamProgress struct {
	mu        sync.Mutex
	send      func(string, any) error
	cancel    context.CancelFunc
	step      int
	planStep  int
	planTotal int
	answering bool
}

type chatStatus struct {
	Stage string `json:"stage"`
	Label string `json:"label"`
	Step  int    `json:"step"`
}

type chatPlanStatus struct {
	chatStatus
	PlanStep  int `json:"plan_step,omitempty"`
	PlanTotal int `json:"plan_total,omitempty"`
}

func progressFor(ctx context.Context) *streamProgress {
	p, _ := ctx.Value(progressKey{}).(*streamProgress)
	return p
}

func (p *streamProgress) setPlan(step, total int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if step >= 1 && total >= planMinSteps && step <= total && total <= planMaxSteps {
		p.planStep = step
		p.planTotal = total
		return
	}
	p.planStep = 0
	p.planTotal = 0
}

func (p *streamProgress) report(stage, tool string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.answering {
		p.mu.Unlock()
		return
	}
	var label string
	switch stage {
	case "received":
		label = "已收到，正在准备处理…"
	case "thinking":
		label = "正在思考"
	case "tool":
		label = toolProgressLabel(tool)
	case "answering":
		p.answering = true
		label = "正在生成回答"
	default:
		p.mu.Unlock()
		return
	}
	p.step++
	base := chatStatus{Stage: stage, Label: label, Step: p.step}
	var payload any = base
	if p.planStep >= 1 && p.planTotal >= planMinSteps && p.planStep <= p.planTotal && p.planTotal <= planMaxSteps {
		payload = chatPlanStatus{
			chatStatus: base,
			PlanStep:   p.planStep,
			PlanTotal:  p.planTotal,
		}
	}
	send := p.send
	cancel := p.cancel
	p.mu.Unlock()
	// Optional notifications cannot fail a turn. A broken SSE transport
	// still cancels upstream work, just like a failed heartbeat.
	if err := send("status", payload); errors.Is(err, context.Canceled) {
		cancel()
	}
}

func toolProgressLabel(name string) string {
	switch name {
	case "gmail_search":
		return "正在搜索邮件"
	case "gmail_read":
		return "正在读取邮件内容"
	case "gmail_digest":
		return "正在汇总邮件"
	case "schedule_list":
		return "正在查看定时任务"
	case "schedule_create":
		return "正在创建定时任务"
	case "memory_search", "memory_recall":
		return "正在回忆相关信息"
	case "conversation_search":
		return "正在查找历史对话"
	}
	if strings.HasPrefix(name, "device_") {
		return "正在读取本机信息"
	}
	return "正在处理相关数据"
}

// One writer for progress, model deltas and keep-alive comments. Before start, errors
// use the existing HTTP/JSON contract. After start the terminal event carries
// the business outcome because HTTP headers have already been flushed.
type eventStream struct {
	w        http.ResponseWriter
	started  bool
	mu       sync.Mutex
	deadline time.Time
	failed   bool
}

func (s *eventStream) hasFailed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed
}

func (s *eventStream) start(traceID, id string) error {
	h := s.w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "private, no-store, no-transform")
	h.Set("X-Accel-Buffering", "no")
	s.started = true
	return s.event("meta", map[string]string{"trace_id": traceID, "conversation_id": id})
}

func (s *eventStream) write(frame string, optional bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rc := http.NewResponseController(s.w)
	// Bound backpressure from status and heartbeat writes. Restore the
	// request deadline (with time for a terminal error) under the same lock.
	if optional && !s.deadline.IsZero() && rc.SetWriteDeadline(time.Now().Add(2*time.Second)) == nil {
		defer rc.SetWriteDeadline(s.deadline)
	}
	if n, err := io.WriteString(s.w, frame); err != nil {
		// A local writer can reject an optional frame without affecting
		// subsequent writes. A partial frame or broken connection is fatal.
		var transport net.Error
		if optional && n == 0 && !errors.As(err, &transport) &&
			!errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
			return err
		}
		s.failed = true
		return context.Canceled
	}
	if err := rc.Flush(); err != nil {
		s.failed = true
		return context.Canceled
	}
	return nil
}

func (s *eventStream) event(name string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.write("event: "+name+"\ndata: "+string(data)+"\n\n", name == "status")
}

func (s *eventStream) delta(text string) error {
	return s.event("delta", map[string]string{"text": text})
}

func (s *eventStream) finish(t *trace, result *chatResult) error {
	if t.Status != http.StatusOK {
		return s.event("error", map[string]any{"status": t.Status, "trace_id": t.ID})
	}
	result.Answer = "" // already delivered in deltas
	return s.event("done", result)
}

// Cancel the upstream request even if a proxy only reports a disconnect on
// the next write. Join the ticker before emitting a terminal event.
func (s *eventStream) heartbeat(parent context.Context, interval time.Duration) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	if deadline, ok := ctx.Deadline(); ok {
		s.deadline = deadline.Add(5 * time.Second)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := s.write(": keep-alive\n\n", true); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	return ctx, func() { cancel(); <-done }
}
