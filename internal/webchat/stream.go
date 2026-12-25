package webchat

import (
	"context"
	"encoding/json"
	"io"
	"mime"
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

// One writer for model deltas and keep-alive comments. Before start, errors
// use the existing HTTP/JSON contract. After start the terminal event carries
// the business outcome because HTTP headers have already been flushed.
type eventStream struct {
	w       http.ResponseWriter
	started bool
	mu      sync.Mutex
}

func (s *eventStream) start(traceID, id string) error {
	h := s.w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "private, no-store, no-transform")
	h.Set("X-Accel-Buffering", "no")
	s.started = true
	return s.event("meta", map[string]string{"trace_id": traceID, "conversation_id": id})
}

func (s *eventStream) write(frame string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := io.WriteString(s.w, frame); err != nil {
		return context.Canceled
	}
	if err := http.NewResponseController(s.w).Flush(); err != nil {
		return context.Canceled
	}
	return nil
}

func (s *eventStream) event(name string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.write("event: " + name + "\ndata: " + string(data) + "\n\n")
}

func (s *eventStream) delta(text string) error {
	return s.event("delta", map[string]string{"text": text})
}

func (s *eventStream) finish(t *trace, result *chatResult) {
	if t.Status != http.StatusOK {
		_ = s.event("error", map[string]any{"status": t.Status, "trace_id": t.ID})
		return
	}
	result.Answer = "" // already delivered in deltas
	_ = s.event("done", result)
}

// Cancel the upstream request even if a proxy only reports a disconnect on
// the next write. Join the ticker before emitting a terminal event.
func (s *eventStream) heartbeat(parent context.Context, interval time.Duration) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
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
				if err := s.write(": keep-alive\n\n"); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	return ctx, func() { cancel(); <-done }
}
