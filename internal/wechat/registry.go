package wechat

import (
	"context"
	"slices"
	"time"
)

// routeRequest carries one inbound message through the command registry.
// line may be rewritten during routing (episode recall, learning shortcuts,
// /plan goals); cmd and fields describe the line as of the rewrite step and
// intentionally stay stale afterwards, mirroring the historical router.
type routeRequest struct {
	ctx     context.Context
	b       *bot
	in      incoming
	id      string
	key     string
	line    string
	cmd     string
	fields  []string
	now     time.Time
	episode bool
}

// routeHandler returns handled=true when it fully answered the message
// (queueing and saving included); handled=false lets routing continue to the
// next registered handler. A non-nil error aborts routing.
type routeHandler func(r *routeRequest) (bool, error)

// routeTable is the ordered command registry. Each phase preserves the
// exact ordering of the former sequential if/switch chain in routeMessage:
//
//	pre   - before the episode/shortcut line rewrite (/task, /google, tools)
//	early - after the rewrite, before the seen mark and cloud dedupe
//	seen  - after markSeen, before the cloud cache write-back is armed
//	tail  - after the defer that records cloud cache hits, ending in handle
type routeTable struct {
	pre   []routeHandler
	early []routeHandler
	seen  []routeHandler
	tail  []routeHandler
}

func commandRoutes() routeTable {
	return routeTable{
		pre: slices.Concat(
			taskRoutes(),
			googleRoutes(),
			actionRoutes(),
		),
		early: slices.Concat(
			mistakeRoutes(),
			quizRoutes(),
			learningRoutes(),
			coachEarlyRoutes(),
			learnRoutes(),
		),
		seen: slices.Concat(
			episodeRoutes(),
			coachControlRoutes(),
			trialRoutes(),
			dataopsRoutes(),
			evaluationRoutes(),
			planInfoRoutes(),
			projectRoutes(),
			coachGateRoutes(),
			planRoutes(),
		),
		tail: slices.Concat(
			cloudRoutes(),
			coachTailRoutes(),
			explainRoutes(),
		),
	}
}

// runRoutes dispatches handlers in registration order and stops at the first
// one that handles the message or fails.
func runRoutes(r *routeRequest, list []routeHandler) (bool, error) {
	for _, h := range list {
		handled, err := h(r)
		if err != nil {
			return true, err
		}
		if handled {
			return true, nil
		}
	}
	return false, nil
}

// projectRoutes sends /project through the generic CLI handler and marks the
// inbound id in the cloud cache so retries do not switch projects twice.
func projectRoutes() []routeHandler {
	return []routeHandler{func(r *routeRequest) (bool, error) {
		if r.cmd != "/project" {
			return false, nil
		}
		r.b.queue(r.b.handle(r.ctx, r.line, r.now), r.in.Token)
		err := r.b.save()
		if err == nil && r.b.cloud != nil {
			r.b.cloud.cache.Set(r.ctx, r.key, "1", 24*time.Hour)
		}
		return true, err
	}}
}
