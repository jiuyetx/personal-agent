// Package budget enforces a shared model token budget across processes.
// Redis holds the distributed counters; an in-process fixed window is the
// fallback when Redis is absent or unreachable, so a cache outage degrades
// the guarantee to per-process instead of stopping model calls entirely.
//
// Accounting is reserve-then-settle: Acquire holds an estimated amount
// before the call and the returned function adjusts it to actual usage.
// Counters live under pa:budget:* to match the deployed Redis ACL, which
// permits only get/set/del/expire/ping/eval, so the scripts below use
// GET+SET inside an atomic Lua evaluation instead of INCRBY.
package budget

import (
	"context"
	"errors"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// ErrBudget rejects a model call before any tokens are spent.
var ErrBudget = errors.New("模型 token 预算已用完，请稍后重试")

const (
	envMinute     = "PA_BUDGET_MINUTE_TOKENS"
	envDay        = "PA_BUDGET_DAY_TOKENS"
	envOutput     = "PA_BUDGET_OUTPUT_TOKENS"
	envRedisAddr  = "PA_BUDGET_REDIS_ADDR"
	envRedisUser  = "PA_BUDGET_REDIS_USERNAME"
	envRedisPass  = "PA_BUDGET_REDIS_PASSWORD"
	defaultOutput = 2048
	minutePrefix  = "pa:budget:min:"
	dayPrefix     = "pa:budget:day:"
	minuteTTL     = 180
	dayTTL        = 172800
	evalTimeout   = 1500 * time.Millisecond
)

// Estimate approximates tokens from UTF-8 payload bytes. Chinese text is
// roughly one token per three bytes, matching the callers' prompt sizes.
func Estimate(bytes int) int { return (max(0, bytes) + 2) / 3 }

// evaler is the single Redis command the limiter needs. *redis.Client and
// *redis.ClusterClient both satisfy it.
type evaler interface {
	Eval(ctx context.Context, script string, keys []string, args ...interface{}) *redis.Cmd
}

// Limiter enforces per-fixed-minute and per-UTC-day token caps. A cap of 0
// disables that window; a negative cap (invalid environment) denies every
// call. The zero value is unlimited.
type Limiter struct {
	rdb    evaler
	minute int
	day    int
	output int

	mu      sync.Mutex
	mWindow string
	mCount  int64
	dWindow string
	dCount  int64
}

// New returns a Limiter with caps from the environment, backed by rdb when
// non-nil. Pass nil for a process-local budget.
func New(rdb evaler) *Limiter {
	l := &Limiter{rdb: rdb, minute: envCap(envMinute), day: envCap(envDay), output: envCap(envOutput)}
	if l.output == 0 {
		l.output = defaultOutput
	}
	return l
}

// FromEnv builds a Limiter that uses Redis when PA_BUDGET_REDIS_ADDR is
// set and falls back to in-process windows otherwise.
func FromEnv() *Limiter {
	l := New(nil)
	if addr := os.Getenv(envRedisAddr); addr != "" {
		l.rdb = redis.NewClient(&redis.Options{
			Addr: addr, Username: os.Getenv(envRedisUser), Password: os.Getenv(envRedisPass),
			Protocol: 2, DisableIdentity: true, MaxRetries: -1,
			DialTimeout: time.Second, ReadTimeout: evalTimeout, WriteTimeout: evalTimeout,
		})
	}
	return l
}

func envCap(name string) int {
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

// windows returns the Redis keys and local window IDs for the current
// fixed minute and UTC day.
func windows() (mKey, dKey, mID, dID string) {
	now := time.Now()
	mID = strconv.FormatInt(now.Unix()/60, 10)
	dID = now.UTC().Format(time.DateOnly)
	return minutePrefix + mID, dayPrefix + dID, mID, dID
}

// Acquire atomically reserves input tokens plus the configured per-call
// output estimate. The returned function settles the reservation to the
// actual total (input+output tokens); call it exactly once, passing the
// input estimate again when real usage is unavailable. ok=false means the
// budget is exhausted and the call must not proceed.
func (l *Limiter) Acquire(ctx context.Context, input int) (func(total int), bool) {
	noop := func(int) {}
	if l == nil || (l.minute == 0 && l.day == 0) {
		return noop, true
	}
	if l.minute < 0 || l.day < 0 || l.output < 0 {
		return noop, false
	}
	amount := max(0, input) + max(0, l.output)
	if amount <= 0 {
		return noop, true
	}
	mKey, dKey, mID, dID := windows()
	if l.rdb != nil {
		allowed, err := l.remoteReserve(ctx, mKey, dKey, amount)
		if err == nil {
			if !allowed {
				return noop, false
			}
			var once sync.Once
			return func(total int) {
				once.Do(func() { l.remoteSettle(mKey, dKey, total-amount) })
			}, true
		}
		// A Redis error degrades to the per-process window; a denial does not.
	}
	return l.local(mID, dID, amount)
}

var reserveScript = `
local amount = tonumber(ARGV[1])
local mcap = tonumber(ARGV[2])
local dcap = tonumber(ARGV[3])
local m = tonumber(redis.call('GET', KEYS[1]) or '0')
local d = tonumber(redis.call('GET', KEYS[2]) or '0')
if (mcap > 0 and m + amount > mcap) or (dcap > 0 and d + amount > dcap) then
  return 0
end
if mcap > 0 then redis.call('SET', KEYS[1], m + amount, 'EX', ARGV[4]) end
if dcap > 0 then redis.call('SET', KEYS[2], d + amount, 'EX', ARGV[5]) end
return 1
`

var settleScript = `
local delta = tonumber(ARGV[1])
local mcap = tonumber(ARGV[2])
local dcap = tonumber(ARGV[3])
if mcap > 0 then
  local m = tonumber(redis.call('GET', KEYS[1]) or '0') + delta
  if m < 0 then m = 0 end
  redis.call('SET', KEYS[1], m, 'EX', ARGV[4])
end
if dcap > 0 then
  local d = tonumber(redis.call('GET', KEYS[2]) or '0') + delta
  if d < 0 then d = 0 end
  redis.call('SET', KEYS[2], d, 'EX', ARGV[5])
end
return 1
`

func (l *Limiter) eval(ctx context.Context, script string, keys []string, args ...interface{}) error {
	ctx, cancel := context.WithTimeout(ctx, evalTimeout)
	defer cancel()
	return l.rdb.Eval(ctx, script, keys, args...).Err()
}

func (l *Limiter) remoteReserve(ctx context.Context, mKey, dKey string, amount int) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, evalTimeout)
	defer cancel()
	n, err := l.rdb.Eval(ctx, reserveScript, []string{mKey, dKey}, amount, l.minute, l.day, minuteTTL, dayTTL).Int()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// remoteSettle uses a fresh context: the request context is often already
// cancelled when the model call returns.
func (l *Limiter) remoteSettle(mKey, dKey string, delta int) {
	_ = l.eval(context.Background(), settleScript, []string{mKey, dKey}, delta, l.minute, l.day, minuteTTL, dayTTL)
}

func (l *Limiter) local(mID, dID string, amount int) (func(int), bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.minute > 0 {
		if l.mWindow != mID {
			l.mWindow, l.mCount = mID, 0
		}
		if l.mCount+int64(amount) > int64(l.minute) {
			return func(int) {}, false
		}
	}
	if l.day > 0 {
		if l.dWindow != dID {
			l.dWindow, l.dCount = dID, 0
		}
		if l.dCount+int64(amount) > int64(l.day) {
			return func(int) {}, false
		}
	}
	if l.minute > 0 {
		l.mCount += int64(amount)
	}
	if l.day > 0 {
		l.dCount += int64(amount)
	}
	var once sync.Once
	return func(total int) {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			delta := int64(total - amount)
			if l.minute > 0 && l.mWindow == mID {
				l.mCount = max(0, l.mCount+delta)
			}
			if l.day > 0 && l.dWindow == dID {
				l.dCount = max(0, l.dCount+delta)
			}
		})
	}, true
}
