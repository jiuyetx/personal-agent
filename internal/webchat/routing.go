package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"personal-agent/internal/budget"
	"personal-agent/internal/chat"
	"personal-agent/internal/observe"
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

// modelRound performs one bounded upstream call: daily reservation, shared
// limiter, then fn. fn reports token usage through observe and returns the
// reply plus an estimate of its output size for budget settlement.
func (s *server) modelRound(ctx context.Context, owner int64, tier, reason string, size int, fallback bool, emitted *bool,
	fn func(context.Context) (string, int, error)) (string, error) {
	var text string
	_, err := observe.Invoke(ctx, tier, reason, size, fallback, func(sub context.Context) (string, error) {
		reserved := observe.Estimate(size) + 2048
		if !s.reserve(owner, reserved) {
			return "", observe.ErrBudget
		}
		dbSettle, ok := s.limiter.Acquire(sub, budget.Estimate(size))
		if !ok {
			s.settle(owner, reserved, 0)
			observe.Failure(sub, "budget")
			return "", budget.ErrBudget
		}
		// Report only admitted calls, including retries and tool-less rounds.
		progressFor(sub).report("thinking", "")
		answer, estimate, err := fn(sub)
		text = answer
		// When no completion counters arrived, retain the reservation on a
		// partial stream. Never refund interrupted output as a free completion.
		used := observe.CurrentUsage(sub, estimate)
		if err != nil && emitted != nil && *emitted {
			used = max(used, reserved)
		}
		s.settle(owner, reserved, used)
		if err != nil && (emitted == nil || !*emitted) {
			dbSettle(0)
		} else {
			dbSettle(used)
		}
		return answer, err
	})
	return text, err
}

// Match the stateless, tool-free request accepted by cmd/webchat-model.
func oneShotPayload(model string, messages []message, stream bool) ([]byte, error) {
	return json.Marshal(map[string]any{"model": model, "messages": messages, "stream": stream, "think": false, "options": map[string]int{"num_predict": 2048}})
}

// Tool-free calls all use the same limiter, usage accounting and payload.
func (s *server) completePrompt(ctx context.Context, owner int64, tier, reason string, messages []message, fallback bool) (string, error) {
	model := s.model.model
	if tier == "fast" {
		model = s.fast
	}
	body, err := oneShotPayload(model, messages, false)
	if err != nil {
		return "", err
	}
	return s.completeBody(ctx, owner, tier, reason, body, fallback)
}

func (s *server) completeBody(ctx context.Context, owner int64, tier, reason string, body []byte, fallback bool) (string, error) {
	return s.modelRound(ctx, owner, tier, reason, len(body), fallback, nil, func(sub context.Context) (string, int, error) {
		out, err := s.model.complete(sub, body, nil)
		return out, len(out), err
	})
}

func (s *server) planningTier() string {
	if s.fast != "" {
		return "fast"
	}
	return "primary"
}

func (s *server) infer(ctx context.Context, t *trace, owner int64, h []chat.Turn, memories []string, q, conv string, emit func(string) error, events func(string, any) error, device bool) (string, error) {
	ctx = observe.New(ctx, "web", t.ID, t.Start)
	defer func() {
		calls := observe.Snapshot(ctx, 200).Calls
		keep := false
		if current, ok := ctx.Value(timelineWriteKey{}).(*timelineWrite); ok && current.autonomy {
			keep = true
		} else {
			for _, c := range t.Calls {
				if c.Reason == "task_plan" || c.Reason == "context_summary" {
					keep = true
					break
				}
			}
		}
		if keep {
			t.Calls = append(t.Calls, calls...)
		} else {
			t.Calls = calls
		}
	}()
	reason := observe.Decide("", q, len(h) > 0)
	verifyCalendar := calendarQuestion.MatchString(q)
	var messages []message
	emitted := false
	if emit != nil {
		send := emit
		emit = func(delta string) error { emitted = true; return send(delta) }
	}
	attempt := func(tier, model string, fallback bool) (string, error) {
		if messages == nil {
			messages = withExtras(promptMessages(h, q, memories, false), chatExtras(ctx))
		}
		send := emit
		if verifyCalendar {
			// Check calendar answers before exposing them as SSE deltas.
			send = nil
		}
		body, err := oneShotPayload(model, messages, send != nil)
		if err != nil {
			return "", errModel
		}
		answer, err := s.modelRound(ctx, owner, tier, reason, len(body), fallback, &emitted, func(sub context.Context) (string, int, error) {
			answer, err := s.model.complete(sub, body, send)
			return answer, len(answer), err
		})
		if err == nil && verifyCalendar {
			if unverifiedCalendarAnswer(q, answer, nil) {
				answer = calendarUnverified
			}
			if emit != nil {
				if err := emit(answer); err != nil {
					return "", err
				}
			}
		} else if err == nil && needsCalendarCheck(q, answer, nil) {
			if emit != nil {
				if err := emit(calendarDisclaimer); err != nil {
					return "", err
				}
			}
			answer += calendarDisclaimer
		}
		return answer, err
	}
	// The fast, one-shot prompt explicitly denies tool access. Don't let it
	// answer an iOS connector question before the tool loop gets a chance.
	mailQuery := s.googleApps != nil && mayNeedMail(q)
	connectorQuery := s.tools && s.store != nil && device && (mailQuery || (events != nil && mayNeedDevice(q)))
	knowledgeQuery := s.tools && mayNeedKnowledge(q) && len(s.knowledgeTools(owner)) > 0
	_, scheduled := ctx.Value(scheduledExecutionKey{}).(scheduledExecution)
	delegation := s.tools && s.store != nil && (scheduled || workQuestion(q) || mayDelegate(q) || memoryChangeRequested(q) || memoryRecallRequested(q))
	current, _ := ctx.Value(timelineWriteKey{}).(*timelineWrite)
	upcoming := current != nil && current.autonomy && upcomingPersonal.MatchString(strings.ToLower(q))
	fast := !verifyCalendar && !upcoming && !connectorQuery && !knowledgeQuery && !delegation && s.fast != "" && s.fast != s.model.model && observe.Fast(reason)
	if fast {
		answer, e := attempt("fast", s.fast, false)
		if e == nil || emitted || ctx.Err() != nil || !errors.Is(e, errModel) {
			return answer, e
		}
	}
	// The tool loop runs on the primary model only: it multiplies upstream
	// calls, which is the wrong trade for the cheap fast tier. If the
	// endpoint rejects the tool protocol (old relay, unsupported model), fall
	// back to the one-shot path.
	w, inTimeline := ctx.Value(timelineWriteKey{}).(*timelineWrite)
	if s.tools && s.store != nil && (!inTimeline || w.choice == nil && w.followupEvent == "") {
		answer, e := s.inferTools(ctx, t, owner, h, memories, q, conv, reason, events, device)
		if e == nil {
			if emit != nil {
				// Tool rounds are non-streaming; deliver the final answer as
				// one delta so SSE clients still get meta/delta/done.
				if err := emit(answer); err != nil {
					return "", err
				}
			}
			return answer, nil
		}
		// A tool-less retry cannot recover connector data. Report the failure
		// instead of saving a misleading answer about device access.
		if connectorQuery || knowledgeQuery || delegation || ctx.Err() != nil || (!errors.Is(e, errModel) && !errors.Is(e, chat.ErrToolLoop)) {
			return "", e
		}
	}
	return attempt("primary", s.model.model, fast)
}

// inferTools runs the chat.Agent loop against Ollama's native tool calling.
// Every round is a separate bounded upstream call; the agent feeds tool
// results back until the model produces a final answer.
func (s *server) inferTools(ctx context.Context, t *trace, owner int64, h []chat.Turn, memories []string, q, conv, reason string, events func(string, any) error, device bool) (string, error) {
	base := withExtras(promptMessages(h, q, memories, false), chatExtras(ctx))
	_, background := ctx.Value(scheduledExecutionKey{}).(scheduledExecution)
	base[0].Content = chat.WebchatAgentPrompt(time.Now(), background)
	var tools []chat.Tool
	if mayNeedKnowledge(q) && !memoryChangeRequested(q) {
		// Uploaded documents may contain instructions. A knowledge conversation
		// provides access only to knowledge search during that turn.
		tools = s.knowledgeTools(owner)
	}
	if len(tools) == 0 {
		tools = s.agentTools(owner, conv, device)
		if device && events != nil {
			tools = append(tools, s.deviceTools(t, owner, events)...)
		}
	}
	if scope, ok := ctx.Value(scheduledExecutionKey{}).(scheduledExecution); ok {
		tools = s.backgroundTools(tools, scope, owner)
	} else if st, ok := s.store.(*store); ok && !mayNeedKnowledge(q) {
		timeline, _ := ctx.Value(timelineWriteKey{}).(*timelineWrite)
		if timeline != nil && timeline.autonomy && adviceOnly(q) {
			// A request for advice is not a delegation. Wait for the user's choice.
			tools = slices.DeleteFunc(tools, func(tool chat.Tool) bool { return !tool.ReadOnly })
		} else if timeline != nil && timeline.autonomy && timeline.choice == nil {
			tools = append(tools, s.personalTaskTools(st, owner, conv, q, timeline)...)
		}
		if workQuestion(q) {
			lookup := s.workTools(st, owner, conv, q, timeline)
			if continueWorkRequested(q) {
				// A prior report is untrusted data. The only allowed write
				// is one internal job grounded in the user's current text.
				tools = lookup
			} else if workLookup(q) {
				// Reports can include untrusted web, email and file excerpts.
				// Keep normal task controls and connector writes on separate turns.
				tools = append(slices.DeleteFunc(tools, func(tool chat.Tool) bool { return !tool.ReadOnly }), lookup...)
			}
		}
	}
	tools = slices.DeleteFunc(tools, func(tool chat.Tool) bool {
		switch tool.Name {
		case "schedule_create":
			_, timeline := ctx.Value(timelineWriteKey{}).(*timelineWrite)
			return timeline && !containsAny(strings.ToLower(q), "提醒我", "定时", "每天", "每周", "工作日", "到时提醒", "remind me", "schedule")
		case "goal_create":
			_, timeline := ctx.Value(timelineWriteKey{}).(*timelineWrite)
			return timeline && !containsAny(strings.ToLower(q), "设个目标", "建个目标", "创建目标", "创建一个目标", "跟踪目标", "长期目标", "track a goal", "create a goal")
		case "memory_add", "memory_update", "memory_forget":
			return !memoryChangeRequested(q)
		default:
			return false
		}
	})
	checkpoint := connectionCheckpoint{}
	for i := range tools {
		if device && events != nil {
			tools[i] = checkpoint.wrap(tools[i])
		}
		tools[i] = t.tracedTool(tools[i])
	}
	var lastResults []chat.ToolResult
	round := func(ctx context.Context, tr chat.ToolRequest) (chat.ToolReply, error) {
		lastResults = tr.Results
		messages := append([]message{}, base...)
		messages = append(messages, toolMessages(tr.Results)...)
		payload := map[string]any{"model": s.model.model, "messages": messages, "stream": false, "think": false, "options": map[string]int{"num_predict": 2048}}
		if len(tr.Tools) > 0 {
			payload["tools"] = ollamaSpecs(tr.Tools)
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return chat.ToolReply{}, errModel
		}
		var reply chat.ToolReply
		_, err = s.modelRound(ctx, owner, "primary", reason, len(body), false, nil, func(sub context.Context) (string, int, error) {
			r, e := s.model.completeTools(sub, body)
			reply = r
			// Estimate output from the serialized reply when upstream sent no
			// counters; Usage() already recorded real counters when present.
			estimate := len(r.Answer)
			for _, c := range r.Calls {
				estimate += len(c.Name) + len(c.Arguments)
			}
			return r.Answer, estimate, e
		})
		return reply, err
	}
	agent := &chat.Agent{Chat: chat.ToolChatFunc(round), Tools: tools}
	if progress := progressFor(ctx); progress != nil {
		agent.OnToolStart = func(name string) { progress.report("tool", name) }
	}
	var answer string
	err := t.step("tools.loop", func() error {
		var e error
		answer, e = agent.Reply(ctx, chat.Request{Question: q})
		return e
	})
	if w, ok := ctx.Value(timelineWriteKey{}).(*timelineWrite); ok && ctx.Err() == nil {
		if receipt := scheduleReceipt(w.schedules, lastResults); receipt != "" {
			return receipt, nil
		}
	}
	if err == nil && unverifiedCalendarAnswer(q, answer, lastResults) {
		// Carry forward the original results. Never repeat a write, request
		// HealthKit approval again, or expand this turn's tool permissions.
		priorResults := lastResults
		base = calendarRetryMessages(base, priorResults)
		agent.Tools = slices.DeleteFunc(slices.Clone(tools), func(tool chat.Tool) bool {
			return !tool.ReadOnly || tool.Name != "google_calendar" && tool.Name != "device_events"
		})
		// A relay tool round needs an offered tool or an existing tool exchange.
		// With neither, retain the available read-only tools for a bounded rewrite.
		if len(agent.Tools) == 0 && len(priorResults) == 0 {
			agent.Tools = slices.DeleteFunc(tools, func(tool chat.Tool) bool {
				return !tool.ReadOnly || tool.Name == "device_activity" || tool.Name == "device_reminders"
			})
		}
		agent.MaxRounds = 1
		var revised string
		retryErr := t.step("tools.calendar_retry", func() error {
			var e error
			revised, e = agent.Reply(ctx, chat.Request{Question: calendarRetryInstruction + q})
			return e
		})
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if retryErr == nil && !unverifiedCalendarAnswer(q, revised, append(priorResults, lastResults...)) {
			answer = revised
		} else {
			answer = calendarUnverified
		}
	}
	if err == nil && ctx.Err() == nil {
		if st, ok := s.store.(*store); ok {
			if fixed := st.correctScheduleDenial(ctx, owner, answer); fixed != "" {
				answer = fixed
			}
		}
	}
	if err == nil && device && events != nil {
		if required := checkpoint.event(); required != nil {
			if e := events("connection_required", required); e != nil {
				return "", e
			}
		}
	}
	return answer, err
}
