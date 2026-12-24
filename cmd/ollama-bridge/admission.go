package main

import (
	"context"
	"time"
)

const chatWaitingSlots = 2
const chatWait = 6 * time.Second

// An admission token accounts for both running and waiting requests.
// Only one request holds a model execution token.
type admission struct {
	admitted, active chan struct{}
	wait             time.Duration
}

func newAdmission(waiting int, wait time.Duration) *admission {
	return &admission{admitted: make(chan struct{}, waiting+1), active: make(chan struct{}, 1), wait: wait}
}

func (a *admission) acquire(ctx context.Context) (func(), bool) {
	if ctx.Err() != nil {
		return nil, false
	}
	select {
	case a.admitted <- struct{}{}:
	default:
		return nil, false
	}
	release := func() { <-a.active; <-a.admitted }
	select {
	case a.active <- struct{}{}:
		if ctx.Err() != nil {
			release()
			return nil, false
		}
		return release, true
	default:
	}
	sub, cancel := context.WithTimeout(ctx, a.wait)
	defer cancel()
	select {
	case a.active <- struct{}{}:
		if sub.Err() != nil {
			release()
			return nil, false
		}
		return release, true
	case <-sub.Done():
		<-a.admitted
		return nil, false
	}
}
