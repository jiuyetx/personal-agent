package observe

import (
	"context"
	"errors"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"personal-agent/internal/modeltrace"
)

// Decide never returns a provider-supplied label. Long or contextual answers
// use the primary model even if the last message is a short follow-up.
func Decide(stage, question string, contextual bool) string {
	switch stage {
	case "rewrite", "summarize", "choose", "compose", "coach", "mail":
		return stage
	}
	if contextual {
		return "context"
	}
	if utf8.RuneCountInString(question) > 120 || strings.ContainsAny(question, "\n`{}") {
		return "complex"
	}
	q := strings.ToLower(question)
	// Short calendar questions still require arithmetic and boundary checks.
	for _, marker := range []string{"分钟", "小时", "星期", "周几", "推迟", "提前", "顺延", "改期", "时区", "日期", "几天后", "天前", "几号", "minute", "hour", "timezone", "time zone", "reschedule", "days later"} {
		if strings.Contains(q, marker) {
			return "complex"
		}
	}
	for _, marker := range []string{"设计", "代码", "架构", "分析", "规划", "推理", "证明", "方案", "比较", "写一个", "实现", "debug", "code", "design", "analy", "explain", "plan ", "prove", "sql", "python", "java"} {
		if strings.Contains(q, marker) {
			return "complex"
		}
	}
	return "short"
}

func Fast(reason string) bool {
	switch reason {
	case "rewrite", "summarize", "short", "choose":
		return true
	}
	return false
}

func Estimate(bytes int) int { return (max(0, bytes) + 2) / 3 }

var ErrBudget = errors.New("模型调用超出预算")

func Limit(name string) int {
	s := os.Getenv(name)
	if s == "" {
		return 0
	}
	n, e := strconv.ParseInt(s, 10, 32)
	if e != nil || n < 0 {
		return -1
	}
	return int(n)
}

func rate(tier string, input, output int) *float64 {
	key := "PA_" + strings.ToUpper(tier)
	get := func(name string) (float64, bool) {
		v, e := strconv.ParseFloat(os.Getenv(key+name), 64)
		return v, e == nil && v >= 0 && v <= 1e8 && !math.IsNaN(v)
	}
	a, ok := get("_INPUT_CNY_PER_M")
	b, yes := get("_OUTPUT_CNY_PER_M")
	if !ok || !yes {
		return nil
	}
	cost := (float64(input)*a + float64(output)*b) / 1e6
	return &cost
}

type attemptKey struct{}
type attempt struct {
	Call
	start time.Time
}

func (a *attempt) setActual(in, out int) {
	if in > 0 && out > 0 && in <= 10000000 && out <= 10000000 {
		a.Input = in
		a.Output = out
		a.Estimated = false
	}
}

func Usage(ctx context.Context, in, out int) {
	if a, _ := ctx.Value(attemptKey{}).(*attempt); a != nil {
		a.setActual(in, out)
	}
}

const maxOllamaTimingUS = int64(3 * time.Minute / time.Microsecond)

// OllamaTimings records optional Ollama terminal-frame breakdown durations
// (cold load, prompt prefill, token decode) in microseconds. Non-positive or
// out-of-range values are ignored so missing legacy data never pollutes stats.
func OllamaTimings(ctx context.Context, loadUS, promptEvalUS, evalUS int64) {
	a, _ := ctx.Value(attemptKey{}).(*attempt)
	if a == nil {
		return
	}
	if loadUS > 0 && loadUS <= maxOllamaTimingUS {
		a.LoadUS = loadUS
	}
	if promptEvalUS > 0 && promptEvalUS <= maxOllamaTimingUS {
		a.PromptEvalUS = promptEvalUS
	}
	if evalUS > 0 && evalUS <= maxOllamaTimingUS {
		a.EvalUS = evalUS
	}
}

func Delta(ctx context.Context, n int) {
	if a, _ := ctx.Value(attemptKey{}).(*attempt); a != nil && n > 0 {
		if a.TTFT == 0 {
			a.TTFT = max(1, time.Since(a.start).Microseconds())
		}
		a.Output += n
	}
}

// ResetTTFT clears TTFT when a streaming tool-loop round emits tool_calls
// instead of a user-facing text answer, so suppressed draft chunks do not
// pollute model TTFT metrics.
func ResetTTFT(ctx context.Context) {
	if a, _ := ctx.Value(attemptKey{}).(*attempt); a != nil {
		a.TTFT = 0
	}
}

func Gateway(ctx context.Context, tier string, queue int64, fallback bool) {
	if a, _ := ctx.Value(attemptKey{}).(*attempt); a != nil {
		if tier == "fast" || tier == "primary" {
			a.Tier = tier
		}
		a.Queue = min(max(0, queue), int64(180000000))
		a.Fallback = fallback
	}
}

// ModelPath records the private Webchat transport diagnostics for this attempt.
func ModelPath(ctx context.Context, path modeltrace.Path) {
	if a, _ := ctx.Value(attemptKey{}).(*attempt); a != nil {
		a.Path = &path
	}
}

func failureLabel(code string) string {
	switch code {
	case "", "busy", "offline", "not_ready", "invalid", "upstream", "interrupted", "budget", "timeout", "cancelled":
		return code
	}
	return "upstream"
}

func Failure(ctx context.Context, code string) {
	if a, _ := ctx.Value(attemptKey{}).(*attempt); a != nil {
		a.Failure = failureLabel(code)
	}
}

func tierLabel(tier string) string {
	switch tier {
	case "primary", "fast", "codex", "codex_fast", "local":
		return tier
	}
	return "primary"
}

func reasonLabel(reason string) string {
	switch reason {
	case "rewrite", "summarize", "choose", "compose", "coach", "short", "context", "complex", "mail",
		"task_plan", "suggestions", "context_summary", "goal_plan", "interest":
		return reason
	case "task-plan":
		return "task_plan"
	case "goal-plan":
		return "goal_plan"
	}
	return "context"
}

// Invoke records one provider attempt, including a blocked or failed attempt.
// The callback reports streaming deltas before reporting final usage counters.
func Invoke(ctx context.Context, tier, reason string, size int, fallback bool, fn func(context.Context) (string, error)) (string, error) {
	r := current(ctx)
	tier, reason = tierLabel(tier), reasonLabel(reason)
	a := &attempt{Call: Call{Tier: tier, Reason: reason, Input: Estimate(size), Estimated: true, Fallback: fallback}, start: time.Now()}
	limit := Limit("PA_MAX_INPUT_BYTES")
	over := limit != 0 && size > limit
	if r != nil {
		r.Lock()
		r.started++
		maxCalls := Limit("PA_MAX_MODEL_CALLS")
		over = over || (maxCalls != 0 && r.started > maxCalls)
		r.Unlock()
	}
	var text string
	var err error
	if over {
		a.Input = 0
		err = ErrBudget
		a.Failure = "budget"
	} else {
		text, err = fn(context.WithValue(ctx, attemptKey{}, a))
	}
	if r == nil {
		return text, err
	}
	if a.Estimated {
		a.Output = Estimate(max(a.Output, len(text)))
	}
	a.Duration = time.Since(a.start).Microseconds()
	if errors.Is(err, ErrBudget) {
		a.Input = 0
		a.Output = 0
		a.Failure = "budget"
	}
	a.OK = err == nil && a.Failure == ""
	if !a.OK {
		if a.Failure == "" {
			a.Failure = "upstream"
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			a.Failure = "cancelled"
		} else if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			a.Failure = "timeout"
		}
	}
	if a.OK || !a.Estimated || a.Output > 0 {
		a.Cost = rate(a.Tier, a.Input, a.Output)
	}
	r.Lock()
	defer r.Unlock()
	a.Offset = max(0, a.start.Sub(r.Start).Microseconds())
	if len(r.Calls) < 32 {
		r.Calls = append(r.Calls, a.Call)
	}
	return text, err
}

// CurrentUsage returns measured tokens if a complete usage frame arrived.
func CurrentUsage(ctx context.Context, outputBytes int) int {
	a, _ := ctx.Value(attemptKey{}).(*attempt)
	if a == nil {
		return 0
	}
	if a.Estimated {
		return a.Input + Estimate(max(outputBytes, a.Output))
	}
	return a.Input + a.Output
}
