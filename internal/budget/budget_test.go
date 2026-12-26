package budget

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/redis/go-redis/v9"
)

func TestUnlimited(t *testing.T) {
	var l *Limiter
	settle, ok := l.Acquire(context.Background(), 100)
	if !ok {
		t.Fatal("nil limiter must allow")
	}
	settle(500)
	if _, ok := New(nil).Acquire(context.Background(), 1<<30); !ok {
		t.Fatal("zero caps must allow")
	}
}

func TestInvalidConfigDenies(t *testing.T) {
	l := &Limiter{minute: -1, day: 0, output: 10}
	if _, ok := l.Acquire(context.Background(), 1); ok {
		t.Fatal("negative cap must deny")
	}
	l = &Limiter{minute: 100, day: 0, output: -1}
	if _, ok := l.Acquire(context.Background(), 1); ok {
		t.Fatal("negative output reserve must deny")
	}
}

func TestLocalMinuteAndDayCaps(t *testing.T) {
	l := &Limiter{minute: 100, day: 1000, output: 10}
	settle, ok := l.Acquire(context.Background(), 50) // reserves 60
	if !ok {
		t.Fatal("first acquire denied")
	}
	if _, ok := l.Acquire(context.Background(), 50); ok {
		t.Fatal("second acquire over minute cap must deny")
	}
	// Settle down to actual usage frees budget for the next call.
	settle(20)
	settle2, ok := l.Acquire(context.Background(), 60) // reserves 70; 20+70=90 <= 100
	if !ok {
		t.Fatal("acquire after settle denied")
	}
	settle2(70)
	// Day cap still has room; minute is now 90 used, 10 left.
	if _, ok := l.Acquire(context.Background(), 5); ok {
		t.Fatal("acquire over remaining minute budget must deny")
	}
}

func TestLocalDayCap(t *testing.T) {
	l := &Limiter{day: 100, output: 10}
	settle, ok := l.Acquire(context.Background(), 50)
	if !ok {
		t.Fatal("first acquire denied")
	}
	settle(60)
	settle2, ok := l.Acquire(context.Background(), 50) // 60+60=120 > 100
	if ok {
		t.Fatal("acquire over day cap must deny")
	}
	settle2(0)
}

func TestSettleIdempotent(t *testing.T) {
	l := &Limiter{minute: 1000, output: 10}
	settle, ok := l.Acquire(context.Background(), 50)
	if !ok {
		t.Fatal("acquire denied")
	}
	settle(30)
	settle(999999) // second call must be a no-op
	if l.mCount != 30 {
		t.Fatalf("counter = %d, want 30", l.mCount)
	}
	if _, ok := l.Acquire(context.Background(), 980); ok {
		t.Fatal("double settle inflated the counter")
	}
}

func TestSettleNeverNegative(t *testing.T) {
	l := &Limiter{minute: 1000, output: 10}
	settle, ok := l.Acquire(context.Background(), 50)
	if !ok {
		t.Fatal("acquire denied")
	}
	settle(0)
	if l.mCount != 0 {
		t.Fatalf("counter = %d, want 0", l.mCount)
	}
}

// fakeRedis scripts the Eval reply and records invocations.
type fakeRedis struct {
	mu      sync.Mutex
	calls   int
	reserve int64
	err     error
}

func (f *fakeRedis) Eval(ctx context.Context, script string, keys []string, args ...interface{}) *redis.Cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	cmd := redis.NewCmd(ctx)
	if f.err != nil {
		cmd.SetErr(f.err)
		return cmd
	}
	if len(keys) != 2 || len(args) != 5 {
		cmd.SetErr(errors.New("bad script args"))
		return cmd
	}
	cmd.SetVal(f.reserve)
	return cmd
}

func TestRemoteReserveAndSettle(t *testing.T) {
	r := &fakeRedis{reserve: 1}
	l := &Limiter{rdb: r, minute: 100000, day: 1000000, output: 10}
	settle, ok := l.Acquire(context.Background(), 50)
	if !ok {
		t.Fatal("remote acquire denied")
	}
	if r.calls != 1 {
		t.Fatalf("eval calls = %d, want 1", r.calls)
	}
	settle(70)
	settle(999) // idempotent: no second eval
	if r.calls != 2 {
		t.Fatalf("eval calls = %d, want 2", r.calls)
	}
}

func TestRemoteDenialDoesNotFallback(t *testing.T) {
	r := &fakeRedis{reserve: 0}
	l := &Limiter{rdb: r, minute: 10, day: 0, output: 1}
	if _, ok := l.Acquire(context.Background(), 100); ok {
		t.Fatal("remote denial must not fall back to local")
	}
	// Local counter must remain untouched.
	if l.mCount != 0 {
		t.Fatalf("local counter polluted: %d", l.mCount)
	}
}

func TestRemoteErrorFallsBackToLocal(t *testing.T) {
	r := &fakeRedis{err: errors.New("redis down")}
	l := &Limiter{rdb: r, minute: 100, day: 0, output: 10}
	settle, ok := l.Acquire(context.Background(), 50) // local reserve 60
	if !ok {
		t.Fatal("fallback acquire denied")
	}
	settle(60)
	if l.mCount != 60 {
		t.Fatalf("local count = %d, want 60", l.mCount)
	}
	if _, ok := l.Acquire(context.Background(), 50); ok {
		t.Fatal("local cap must still apply after redis error")
	}
}
