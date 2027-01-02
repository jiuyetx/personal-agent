package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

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
	planCandidate := classifyDelegation(q)
	delegation := s.tools && s.store != nil && (scheduled || workQuestion(q) || mayDelegate(q) || memoryChangeRequested(q) || memoryRecallRequested(q) || planCandidate.ShouldPlan)
	current, _ := ctx.Value(timelineWriteKey{}).(*timelineWrite)
	upcoming := current != nil && current.autonomy && upcomingPersonal.MatchString(strings.ToLower(q))
	fast := !verifyCalendar && !upcoming && !connectorQuery && !knowledgeQuery && !delegation && s.fast != "" && s.fast != s.model.model && observe.Fast(reason)
	// Fast-path 0 DB query guard: when fast == true && (w == nil || w.choice == nil),
	// never query chat_plans so fast-tier latency has zero regression.
	if fast && (current == nil || current.choice == nil) {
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
	resumedPlan := s.tryResumeClarificationPlan(ctx, owner, conv, q, w)
	if resumedPlan != nil {
		ctx = context.WithValue(ctx, activePlanKey{}, resumedPlan)
	}
	if s.tools && s.store != nil && (!inTimeline || (w.choice == nil && w.followupEvent == "") || resumedPlan != nil) {
		answer, alreadyEmitted, e := s.inferTools(ctx, t, owner, h, memories, q, conv, reason, emit, events, device)
		if e == nil {
			if emit != nil && !alreadyEmitted {
				if err := emit(answer); err != nil {
					return "", err
				}
			}
			return answer, nil
		}
		// Never fall back after partial output has already reached the client.
		if emitted || connectorQuery || knowledgeQuery || delegation || resumedPlan != nil || ctx.Err() != nil || (!errors.Is(e, errModel) && !errors.Is(e, chat.ErrToolLoop)) {
			return "", e
		}
	}
	return attempt("primary", s.model.model, fast)
}

type activePlanKey struct{}

// tryResumeClarificationPlan loads an awaiting_clarification plan ONLY when
// the user clicked a suggestion choice (w.choice != nil, not Refresh, no
// followupEvent) and the stored plan matches w.choice.Revision and is unexpired.
func (s *server) tryResumeClarificationPlan(ctx context.Context, owner int64, conv, q string, w *timelineWrite) *chatPlan {
	if plannerDisabled() || w == nil || w.choice == nil || w.choice.Refresh || w.followupEvent != "" {
		return nil
	}
	ps, ok := s.store.(planStore)
	if !ok {
		return nil
	}
	plan, err := ps.planLoad(ctx, owner, conv)
	if err != nil || !plan.canResumeClarification(w.choice.Revision, time.Now().UTC()) {
		return nil
	}
	if plan.Payload.ResolvedParams == nil {
		plan.Payload.ResolvedParams = make(map[string]string)
	}
	choiceText := strings.TrimSpace(q)
	if choiceText != "" {
		plan.Payload.ResolvedParams["clarification"] = clipRunes(choiceText, 120)
	}
	for _, idx := range w.choice.Options {
		pos := idx - 1
		if pos >= 0 && pos < len(plan.Payload.ClarifyOptions) {
			opt := plan.Payload.ClarifyOptions[pos]
			for k, v := range opt.Params {
				plan.Payload.ResolvedParams[k] = v
			}
			if choiceText == "" && opt.Label != "" {
				plan.Payload.ResolvedParams["clarification"] = opt.Label
			}
		}
	}
	if choiceText != "" {
		for _, opt := range plan.Payload.ClarifyOptions {
			if opt.Label == choiceText || opt.ChoiceID == choiceText {
				for k, v := range opt.Params {
					plan.Payload.ResolvedParams[k] = v
				}
				break
			}
		}
	}
	plan.Status = planStatusActive
	advancePlanProgress(&plan, false)
	return &plan
}

const toolDraftHoldRunes = 32

type toolStreamGate struct {
	q        string
	results  []chat.ToolResult
	evidence []calendarEventEvidence
	hasTools bool
	emit     func(string) error

	pending        strings.Builder
	emitted        strings.Builder
	currentLine    strings.Builder // complete logical line from the last '\n' across chunk splits
	inSection      bool
	holdingSection bool
	aborted        bool
}

func newToolStreamGate(q string, results []chat.ToolResult, hasTools bool, emit func(string) error) *toolStreamGate {
	return &toolStreamGate{
		q:        q,
		results:  results,
		evidence: calendarEvidence(results),
		hasTools: hasTools,
		emit:     emit,
	}
}

func (g *toolStreamGate) hasEmitted() bool {
	return g.emitted.Len() > 0
}

func (g *toolStreamGate) emitSlice(s string) error {
	if s == "" {
		return nil
	}
	if err := g.emit(s); err != nil {
		return err
	}
	g.emitted.WriteString(s)
	g.trackLineState(s)
	return nil
}

// trackLineState maintains the exact logical line across arbitrary token splits
// so multi-token headings like "会"+"议"+"安"+"排"+"："+"\n" are never missed.
func (g *toolStreamGate) trackLineState(s string) {
	for {
		idx := strings.IndexByte(s, '\n')
		if idx < 0 {
			g.currentLine.WriteString(s)
			return
		}
		g.currentLine.WriteString(s[:idx])
		line := strings.TrimSpace(g.currentLine.String())
		g.currentLine.Reset()
		if line != "" && len(calendarClocks(line)) == 0 {
			if strings.HasPrefix(line, "#") || strings.HasSuffix(strings.TrimRight(line, "*_"), ":") ||
				strings.HasSuffix(strings.TrimRight(line, "*_"), "：") {
				g.inSection = calendarTopic.MatchString(line)
			}
		}
		s = s[idx+1:]
	}
}

// lastCompleteBoundary returns the byte offset right after the last complete
// line ('\n') or complete sentence terminator ('。','！','？', or ASCII '.','!','?'
// followed by whitespace/end). Flushing only at complete boundaries prevents
// mid-sentence dangling fragments and split-token heading misses.
func lastCompleteBoundary(s string) int {
	best := -1
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		end := i + size
		switch r {
		case '\n', '。', '！', '？':
			best = end
		case '.', '!', '?':
			if end == len(s) {
				best = end
			} else if next, _ := utf8.DecodeRuneInString(s[end:]); unicode.IsSpace(next) {
				best = end
			}
		}
		i = end
	}
	return best
}

// safeEmitPrefix returns the longest prefix of candidate (up to a complete line
// or sentence boundary) that neither enters a calendar section heading nor
// contains any unverified calendar/schedule-denial hazard.
func (g *toolStreamGate) safeEmitPrefix(candidate string) (emitPart, holdPart string, heldSection, abort bool) {
	// Evaluate full logical lines in candidate first so a trailing heading like
	// "以下是你的会议：\n" is held cleanly without leaking a dangling heading.
	offset := 0
	simLine := g.currentLine.String()
	simInSection := g.inSection
	for offset < len(candidate) {
		relNL := strings.IndexByte(candidate[offset:], '\n')
		var seg string
		completeLine := false
		if relNL >= 0 {
			seg = candidate[offset : offset+relNL+1]
			completeLine = true
		} else {
			seg = candidate[offset:]
		}
		fullLine := simLine + strings.TrimSuffix(seg, "\n")
		if hasScheduleDenialHazard(fullLine) {
			return candidate[:offset], candidate[offset:], false, true
		}
		if simInSection || hasCalendarTextHazard(fullLine) {
			if !completeLine {
				// Hold an incomplete hazardous line until '\n' or done:true.
				return candidate[:offset], candidate[offset:], false, false
			}
			if isCalendarSectionHeading(fullLine) {
				// Hold the heading itself so it never leaks dangling before a ghost event.
				return candidate[:offset], candidate[offset:], true, false
			}
			if needsCalendarCheck(g.q, g.emitted.String()+candidate[:offset+len(seg)], g.evidence) {
				return candidate[:offset], candidate[offset:], false, true
			}
		}
		if completeLine {
			trimmed := strings.TrimSpace(fullLine)
			if trimmed != "" && len(calendarClocks(trimmed)) == 0 {
				if strings.HasPrefix(trimmed, "#") || strings.HasSuffix(strings.TrimRight(trimmed, "*_"), ":") ||
					strings.HasSuffix(strings.TrimRight(trimmed, "*_"), "：") {
					simInSection = calendarTopic.MatchString(trimmed)
				}
			}
			simLine = ""
		} else {
			simLine = fullLine
		}
		offset += len(seg)
	}
	return candidate, "", false, false
}

func (g *toolStreamGate) onChunk(chunk string) error {
	g.pending.WriteString(chunk)
	if g.aborted || g.holdingSection {
		return nil
	}
	p := g.pending.String()
	if g.emitted.Len() == 0 {
		trimmed := strings.TrimLeftFunc(p, unicode.IsSpace)
		if trimmed == "" {
			return nil
		}
		if g.hasTools {
			if looksLikeToolDraft(trimmed) {
				return nil
			}
			if utf8.RuneCountInString(trimmed) < toolDraftHoldRunes {
				return nil
			}
		}
		p = trimmed
	}

	boundary := lastCompleteBoundary(p)
	if boundary <= 0 {
		return nil
	}
	candidate := p[:boundary]
	rest := p[boundary:]
	emitPart, holdPart, heldSection, abort := g.safeEmitPrefix(candidate)
	if abort {
		g.aborted = true
		if emitPart != "" {
			g.pending.Reset()
			g.pending.WriteString(holdPart + rest)
			return g.emitSlice(emitPart)
		}
		return nil
	}
	if heldSection {
		g.holdingSection = true
		if emitPart != "" {
			g.pending.Reset()
			g.pending.WriteString(holdPart + rest)
			return g.emitSlice(emitPart)
		}
		return nil
	}
	if emitPart == "" {
		return nil
	}
	g.pending.Reset()
	g.pending.WriteString(holdPart + rest)
	return g.emitSlice(emitPart)
}

func questionForURLAllowlist(q string, timeline *timelineWrite) string {
	if timeline == nil {
		return q
	}
	original := strings.TrimSpace(timeline.originalQuestion)
	if timeline.source == nil || timeline.choice == nil || timeline.choice.Refresh {
		return original
	}
	// Clients send the selected suggestion titles as the message for a click.
	// URLs in those titles are generated by the model.
	titles := make([]string, 0, len(timeline.choice.Options))
	for _, n := range timeline.choice.Options {
		titles = append(titles, timeline.source.Suggestions[n-1].Title)
	}
	if original == strings.TrimSpace(strings.Join(titles, "、")) {
		return ""
	}
	return original
}

// inferTools runs the chat.Agent loop against Ollama's native tool calling.
// Every round is a separate bounded upstream call; the agent feeds tool
// results back until the model produces a final answer.
func (s *server) inferTools(ctx context.Context, t *trace, owner int64, h []chat.Turn, memories []string, q, conv, reason string, emit func(string) error, events func(string, any) error, device bool) (_ string, _ bool, err error) {
	ctx, taint := withTurnTaintTracker(ctx)
	timeline, _ := ctx.Value(timelineWriteKey{}).(*timelineWrite)
	ctx = withTurnAllowedURLs(ctx, questionForURLAllowlist(q, timeline))
	extras := slices.Clone(chatExtras(ctx))
	write, _ := ctx.Value(turnPlanWriteKey{}).(*turnPlanWrite)
	activePlan, _ := ctx.Value(activePlanKey{}).(*chatPlan)
	var revision int64
	if write != nil {
		revision = write.revision
	} else if activePlan != nil {
		// A resumed plan was bound to the immediately preceding choice.
		revision = activePlan.SourceRevision + 1
	}
	ps, planStorage := s.store.(planStore)
	if planStorage && revision > 1 {
		if activePlan != nil {
			taint.inherited = activePlan.isTainted(revision)
		} else {
			prior, loadErr := ps.planLoad(ctx, owner, conv)
			// A missing row is normal; a read failure leaves Wall 1 enabled.
			taint.inherited = prior.isTainted(revision) || loadErr != nil && !errors.Is(loadErr, errMissing)
		}
	}
	if activePlan == nil {
		if dp := classifyDelegation(q); dp.ShouldPlan {
			activePlan = &chatPlan{
				OwnerID:        owner,
				ConversationID: conv,
				Status:         planStatusActive,
				SourceRevision: revision,
				Payload:        dp.Payload,
			}
		}
	}
	if activePlan != nil {
		if block := plannerContextBlock(*activePlan); block != "" {
			extras = append(extras, block)
		}
	}
	defer func() {
		if err != nil || ctx.Err() != nil || !planStorage || revision == 0 {
			return
		}
		freshTaint := taint.tainted.Load()
		if activePlan != nil {
			activePlan.SourceRevision = revision
			activePlan.Status = planStatusDone
			if activePlan.Payload.StallCount >= chat.DefaultMaxStallRounds {
				activePlan.Status = planStatusHalted
				activePlan.Payload.HaltReason = "stalled"
			}
			if freshTaint {
				activePlan.TaintedUntilRev = max(activePlan.TaintedUntilRev, taintWatermarkForRev(revision))
			}
		}
		if write != nil {
			write.plan, write.freshTaint = activePlan, freshTaint
		} else if activePlan != nil {
			_ = ps.planSave(ctx, *activePlan)
		}
	}()
	base := withExtras(promptMessages(h, q, memories, false), extras)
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
	var planFamilies []string
	if activePlan != nil {
		planFamilies = append(planFamilies, activePlan.Payload.ToolFamilies...)
	}
	var sticky []string
	if mayDelegate(q) || workQuestion(q) {
		sticky = append(sticky, "workflow_start", "work_search", "work_result", "work_continue", "personal_task_create", "personal_task_control")
		planFamilies = append(planFamilies, "work")
	}
	tools = cascadeSelectTools(tools, cascadeInput{
		Question:     q,
		RecentTools:  sticky,
		PlanFamilies: planFamilies,
	})
	markConcurrentReadOnly(tools)
	checkpoint := connectionCheckpoint{}
	for i := range tools {
		if device && events != nil {
			tools[i] = checkpoint.wrap(tools[i])
		}
		tools[i] = t.tracedTool(tools[i])
	}
	calRisk := hasCalendarStreamRisk(q)
	schedIntent := scheduleIntentQuestion(q)
	inCalendarRetry := false
	var lastResults []chat.ToolResult
	var lastGate *toolStreamGate
	round := func(ctx context.Context, tr chat.ToolRequest) (chat.ToolReply, error) {
		lastResults = tr.Results
		lastGate = nil
		messages := append([]message{}, base...)
		messages = append(messages, toolMessages(tr.Results)...)
		mustBuffer := emit == nil ||
			inCalendarRetry ||
			(timeline != nil && len(timeline.schedules) > 0) ||
			schedIntent ||
			calRisk
		streamRound := !mustBuffer
		payload := map[string]any{"model": s.model.model, "messages": messages, "stream": streamRound, "think": false, "options": map[string]int{"num_predict": 2048}}
		if len(tr.Tools) > 0 {
			payload["tools"] = ollamaSpecs(tr.Tools)
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return chat.ToolReply{}, errModel
		}
		var roundEmitted bool
		var onChunk func(string) error
		var hasEmitted func() bool
		if streamRound {
			gate := newToolStreamGate(q, tr.Results, len(tr.Tools) > 0, func(delta string) error {
				roundEmitted = true
				return emit(delta)
			})
			lastGate = gate
			onChunk = gate.onChunk
			hasEmitted = gate.hasEmitted
		}
		var reply chat.ToolReply
		_, err = s.modelRound(ctx, owner, "primary", reason, len(body), false, &roundEmitted, func(sub context.Context) (string, int, error) {
			r, e := s.model.completeTools(sub, body, onChunk, hasEmitted)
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
	progress := progressFor(ctx)
	if progress != nil && activePlan != nil {
		step, total := planProgressNumbers(activePlan)
		progress.setPlan(step, total)
	}
	agent.OnToolStart = func(name string) {
		switch {
		case name == "gmail_read", name == "memory_search", name == "knowledge_search", strings.HasPrefix(name, "device_"):
			markTurnSensitiveRead(ctx)
		}
		if progress != nil {
			progress.report("tool", name)
		}
	}
	if activePlan != nil {
		agent.OnRoundComplete = func(_ int, _ []chat.ToolResult, stalled bool) {
			advancePlanProgress(activePlan, stalled)
			if progress != nil {
				step, total := planProgressNumbers(activePlan)
				progress.setPlan(step, total)
			}
		}
	}
	var answer string
	err = t.step("tools.loop", func() error {
		var e error
		answer, e = agent.Reply(ctx, chat.Request{Question: q})
		return e
	})
	emittedGate := lastGate
	alreadyEmitted := emittedGate != nil && emittedGate.emitted.Len() > 0
	if err != nil {
		return "", alreadyEmitted, err
	}
	if !alreadyEmitted && timeline != nil && ctx.Err() == nil {
		if receipt := scheduleReceipt(timeline.schedules, lastResults); receipt != "" {
			return receipt, false, nil
		}
	}
	calendarRetried := false
	if unverifiedCalendarAnswer(q, answer, lastResults) {
		// Carry forward the original results. Never repeat a write, request
		// HealthKit approval again, or expand this turn's tool permissions.
		calendarRetried = true
		inCalendarRetry = true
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
			return "", alreadyEmitted, ctx.Err()
		}
		if retryErr == nil && !unverifiedCalendarAnswer(q, revised, append(priorResults, lastResults...)) {
			answer = revised
		} else {
			answer = calendarUnverified
		}
	}
	denialFixed := ""
	if ctx.Err() == nil {
		if st, ok := s.store.(*store); ok {
			denialFixed = st.correctScheduleDenial(ctx, owner, answer)
			if denialFixed != "" && !alreadyEmitted {
				answer = denialFixed
			}
		}
	}
	if alreadyEmitted {
		// Safe prefix was already streamed; append either the verified retry /
		// denial correction or the remaining withheld safe tail so SSE == DB.
		switch {
		case denialFixed != "":
			suffix := "\n\n" + denialFixed
			if e := emit(suffix); e != nil {
				return "", true, e
			}
			answer = emittedGate.emitted.String() + suffix
		case calendarRetried:
			suffix := "\n\n" + answer
			if e := emit(suffix); e != nil {
				return "", true, e
			}
			answer = emittedGate.emitted.String() + suffix
		default:
			tail := strings.TrimRightFunc(emittedGate.pending.String(), unicode.IsSpace)
			if tail != "" {
				if e := emit(tail); e != nil {
					return "", true, e
				}
				emittedGate.emitted.WriteString(tail)
			}
			answer = emittedGate.emitted.String()
		}
	}
	if ctx.Err() == nil && device && events != nil {
		if required := checkpoint.event(); required != nil {
			if e := events("connection_required", required); e != nil {
				return "", alreadyEmitted, e
			}
		}
	}
	return answer, alreadyEmitted, nil
}
