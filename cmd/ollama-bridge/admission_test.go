package main

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestBoundedChatQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newAdmission(2, 50*time.Millisecond)
		release, ok := g.acquire(t.Context())
		if !ok {
			t.Fatal("first request refused")
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan bool, 2)
		go func() { _, ok := g.acquire(ctx); done <- ok }()
		go func() { _, ok := g.acquire(t.Context()); done <- ok }()
		synctest.Wait()
		if len(g.admitted) != 3 || len(g.active) != 1 {
			t.Fatal("wrong admission occupancy")
		}
		if _, ok := g.acquire(t.Context()); ok {
			t.Fatal("queue overflow accepted")
		}
		cancel()
		if <-done {
			t.Fatal("canceled waiter admitted")
		}
		if <-done {
			t.Fatal("expired waiter admitted")
		}
		release()
		again, ok := g.acquire(t.Context())
		if !ok {
			t.Fatal("slots leaked")
		}
		again()
		if len(g.admitted) != 0 || len(g.active) != 0 {
			t.Fatal("tokens leaked")
		}
	})
}
