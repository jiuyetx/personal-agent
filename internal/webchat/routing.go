package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"personal-agent/internal/observe"
	"personal-agent/internal/webprompt"
)

// The server permits one active chat per owner. A short-lived daily meter
// stores numbers only, and is neither published to the operator nor shared
// across processes. Reserve before either attempt; reconcile on completion.
type dailyUsage struct {
	day    string
	tokens map[int64]int
}

func (s *server) reserve(owner int64, n int) bool {
	if s.dailyLimit == 0 {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	day := time.Now().UTC().Format(time.DateOnly)
	if s.meter.day != day {
		s.meter = dailyUsage{day, map[int64]int{}}
	}
	if s.meter.tokens[owner]+n > s.dailyLimit {
		return false
	}
	s.meter.tokens[owner] += n
	return true
}

func (s *server) settle(owner int64, n, actual int) {
	if s.dailyLimit == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.meter.day == time.Now().UTC().Format(time.DateOnly) {
		s.meter.tokens[owner] += actual - n
	}
}

func (s *server) infer(ctx context.Context, t *trace, owner int64, h []turn, q string, emit func(string) error) (string, error) {
	ctx = observe.New(ctx, "web", t.ID, t.Start)
	defer func() { t.Calls = observe.Snapshot(ctx, 200).Calls }()
	reason := observe.Decide("", q, len(h) > 0)
	messages := promptMessages(h, q)
	fast := s.fast != "" && s.fast != s.model.model && observe.Fast(reason)
	if x := s.experiment.assign(owner); x != nil {
		t.Experiment = x
		messages[0].Content = webprompt.Text(x.Prompt)
		if x.Model != "auto" {
			fast = x.Model == "fast"
			reason = "experiment"
		}
	}
	emitted := false
	if emit != nil {
		send := emit
		emit = func(delta string) error { emitted = true; return send(delta) }
	}
	attempt := func(tier, model string, fallback bool) (string, error) {
		body, err := json.Marshal(map[string]any{"model": model, "messages": messages, "stream": emit != nil, "think": false, "options": map[string]int{"num_predict": 2048}})
		if err != nil {
			return "", errModel
		}
		size := len(body)
		return observe.Invoke(ctx, tier, reason, size, fallback, func(sub context.Context) (string, error) {
			reserved := observe.Estimate(size) + 2048
			if !s.reserve(owner, reserved) {
				return "", observe.ErrBudget
			}
			answer, err := s.model.complete(sub, body, emit)
			// When no completion counters arrived, retain the reservation on a
			// partial stream. Never refund interrupted output as a free completion.
			used := observe.CurrentUsage(sub, len(answer))
			if err != nil && emitted {
				used = max(used, reserved)
			}
			s.settle(owner, reserved, used)
			return answer, err
		})
	}
	if fast {
		answer, e := attempt("fast", s.fast, false)
		if e == nil || emitted || ctx.Err() != nil || !errors.Is(e, errModel) {
			return answer, e
		}
	}
	return attempt("primary", s.model.model, fast)
}
