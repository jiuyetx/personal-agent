// Package schedule parses owner-supplied run expressions and computes the
// next fire time for recurring personal tasks. Expressions are data, never
// shell commands or scripts.
package schedule

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	Reminder  = "reminder" // deliver the text verbatim at fire time
	Prompt    = "prompt"   // run the text as a chat question and deliver the answer

	Active    = "active"
	Paused    = "paused"
	Done      = "done"
	Cancelled = "cancelled"
	Failed    = "failed"
)

// China is the display and input zone for every scheduled task, matching the
// rest of the personal agent surface.
var China = time.FixedZone("CST", 8*3600)

const (
	MinInterval = time.Minute
	MaxInterval = 366 * 24 * time.Hour
	// cronHorizon bounds the forward search for a matching wall-clock time.
	cronHorizon = 366*5 + 2
)

// Task is one scheduled job owned by a single authenticated scope. Spec is
// the canonical expression produced by Schedule.String; NextRunAt is the
// authoritative UTC fire time.
type Task struct {
	ID        string    `json:"id"`
	Owner     string    `json:"owner,omitempty"`
	Kind      string    `json:"kind"`
	Text      string    `json:"text"`
	Project   string    `json:"project,omitempty"`
	Spec      string    `json:"spec"`
	NextRunAt time.Time `json:"next_run_at"`
	LastRunAt time.Time `json:"last_run_at,omitempty"`
	Runs      int       `json:"runs"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

func ValidKind(kind string) bool { return kind == Reminder || kind == Prompt }

func (t Task) Active() bool { return t.Status == Active || t.Status == "" }

// NewID returns an unpredictable short identifier safe for URLs and logs.
func NewID() string {
	var b [5]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("t%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// Schedule is a parsed run expression. Exactly one of Once, Every or Cron is
// set; Cron holds a canonical five-field expression evaluated in Loc.
type Schedule struct {
	Once  time.Time
	Every time.Duration
	Cron  string
	Loc   *time.Location
}

// Parse accepts the user/model-facing grammar:
//
//	in 30m|2h|1d            one-shot relative delay
//	once 2026-01-05 09:00   one-shot absolute time (China zone, or RFC3339)
//	every 30m|2h|1d         fixed interval anchored at creation
//	@hourly | @daily HH:MM | @weekdays HH:MM | @weekly mon,wed HH:MM | @monthly 1 HH:MM
//	<min> <hour> <dom> <mon> <dow>   standard five-field cron
func Parse(when string, now time.Time) (Schedule, error) {
	s := Schedule{Loc: China}
	w := strings.Join(strings.Fields(when), " ")
	if w == "" || len(w) > 128 {
		return s, errors.New("时间表达式为空或过长")
	}
	switch {
	case strings.HasPrefix(w, "in "):
		d, err := parseDelay(w[3:])
		if err != nil {
			return s, err
		}
		s.Once = now.Add(d)
		return s, nil
	case strings.HasPrefix(w, "once "):
		at, err := parseOnce(w[5:])
		if err != nil {
			return s, err
		}
		s.Once = at
		return s, nil
	case strings.HasPrefix(w, "every "):
		d, err := parseDelay(w[6:])
		if err != nil {
			return s, err
		}
		s.Every = d
		return s, nil
	case strings.HasPrefix(w, "@"):
		cron, err := aliasCron(w)
		if err != nil {
			return s, err
		}
		s.Cron = cron
		return s, nil
	default:
		if _, err := parseCron(w); err != nil {
			return s, err
		}
		s.Cron = w
		return s, nil
	}
}

// String renders the canonical stored expression. "in" delays are resolved to
// an absolute "once" so restarts cannot shift the fire time.
func (s Schedule) String() string {
	switch {
	case !s.Once.IsZero():
		return "once " + s.Once.In(China).Format("2006-01-02 15:04")
	case s.Every != 0:
		return "every " + s.Every.String()
	default:
		return s.Cron
	}
}

// First returns the first fire time strictly after now, or false when the
// expression can never fire (a past one-shot).
func (s Schedule) First(now time.Time) (time.Time, bool) {
	switch {
	case !s.Once.IsZero():
		if s.Once.After(now) {
			return s.Once, true
		}
		return time.Time{}, false
	case s.Every != 0:
		return now.Add(s.Every), true
	default:
		return cronNext(s.Cron, now, s.Loc)
	}
}

// Next returns the fire time following fireAt. now bounds interval catch-up:
// an interval task that slept through cycles resumes at the first slot after
// now instead of replaying each missed fire.
func (s Schedule) Next(fireAt, now time.Time) (time.Time, bool) {
	switch {
	case !s.Once.IsZero():
		return time.Time{}, false
	case s.Every != 0:
		next := fireAt.Add(s.Every)
		if !next.After(now) {
			steps := (now.Sub(next))/s.Every + 1
			next = next.Add(steps * s.Every)
		}
		return next, true
	default:
		return cronNext(s.Cron, fireAt, s.Loc)
	}
}

// ParseStored re-parses a canonical expression from Task.Spec. "in" delays do
// not appear in canonical form; any input that still parses is accepted.
func ParseStored(spec string) (Schedule, error) {
	return Parse(spec, time.Now())
}

func parseDelay(w string) (time.Duration, error) {
	d, err := time.ParseDuration(w)
	if err != nil || d < MinInterval || d > MaxInterval {
		return 0, errors.New("间隔需在 1 分钟至 366 天之间，例如 in 30m、every 2h")
	}
	return d, nil
}

func parseOnce(w string) (time.Time, error) {
	if at, err := time.ParseInLocation("2006-01-02 15:04", w, China); err == nil {
		return at, nil
	}
	if at, err := time.Parse(time.RFC3339, w); err == nil {
		return at, nil
	}
	return time.Time{}, errors.New("一次性时间格式为 once YYYY-MM-DD HH:MM（北京时间）")
}

var cronNames = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
	"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
}

func aliasCron(w string) (string, error) {
	f := strings.Fields(w)
	bad := errors.New("别名格式：@hourly、@daily HH:MM、@weekdays HH:MM、@weekly 星期 HH:MM、@monthly 日 HH:MM（北京时间）")
	clock := func(i int) (string, bool) {
		if i+1 >= len(f) {
			return "", false
		}
		t, err := time.Parse("15:04", f[i+1])
		if err != nil {
			return "", false
		}
		return fmt.Sprintf("%d %d", t.Minute(), t.Hour()), true
	}
	switch f[0] {
	case "@hourly":
		if len(f) != 1 {
			return "", bad
		}
		return "0 * * * *", nil
	case "@daily":
		if len(f) != 2 {
			return "", bad
		}
		c, ok := clock(0)
		if !ok {
			return "", bad
		}
		return c + " * * *", nil
	case "@weekdays":
		if len(f) != 2 {
			return "", bad
		}
		c, ok := clock(0)
		if !ok {
			return "", bad
		}
		return c + " * * mon-fri", nil
	case "@weekly":
		if len(f) != 3 {
			return "", bad
		}
		var days []string
		for _, d := range strings.Split(f[1], ",") {
			n, ok := cronNames[strings.ToLower(d)]
			if !ok || n > 6 {
				return "", bad
			}
			days = append(days, strings.ToLower(d))
		}
		c, ok := clock(1)
		if !ok {
			return "", bad
		}
		return c + " * * " + strings.Join(days, ","), nil
	case "@monthly":
		if len(f) != 3 {
			return "", bad
		}
		day, err := strconv.Atoi(f[1])
		if err != nil || day < 1 || day > 31 {
			return "", bad
		}
		c, ok := clock(1)
		if !ok {
			return "", bad
		}
		return c + " " + strconv.Itoa(day) + " * *", nil
	}
	return "", bad
}

// cronSpec holds five parsed fields as bitmasks over their numeric value.
type cronSpec struct {
	min, hour, dom, month uint64
	dow                  uint8
	domAny, dowAny       bool
}

func parseCron(expr string) (cronSpec, error) {
	f := strings.Fields(expr)
	if len(f) != 5 {
		return cronSpec{}, errors.New("cron 需要五个字段：分 时 日 月 周，例如 0 9 * * mon-fri")
	}
	var c cronSpec
	var err error
	if c.min, err = parseField(f[0], 0, 59, false); err != nil {
		return c, fmt.Errorf("分钟字段无效：%w", err)
	}
	if c.hour, err = parseField(f[1], 0, 23, false); err != nil {
		return c, fmt.Errorf("小时字段无效：%w", err)
	}
	if c.dom, c.domAny, err = parseFieldAny(f[2], 1, 31, false); err != nil {
		return c, fmt.Errorf("日字段无效：%w", err)
	}
	if c.month, err = parseField(f[3], 1, 12, true); err != nil {
		return c, fmt.Errorf("月字段无效：%w", err)
	}
	dow, dowAny, err := parseFieldAny(f[4], 0, 7, true)
	if err != nil {
		return c, fmt.Errorf("周字段无效：%w", err)
	}
	c.dowAny = dowAny
	for d := 0; d <= 7; d++ {
		if dow&(1<<uint(d)) != 0 {
			c.dow |= 1 << uint(d % 7)
		}
	}
	return c, nil
}

// parseField returns a bitmask of allowed values.
func parseField(s string, lo, hi int, names bool) (uint64, error) {
	bits, _, err := parseFieldAny(s, lo, hi, names)
	return bits, err
}

// parseFieldAny parses one cron field: comma lists of "*", "a", "a-b",
// "*/n", "a-b/n" and "a/n" (a through hi step n). any reports a bare "*".
func parseFieldAny(s string, lo, hi int, names bool) (uint64, bool, error) {
	var bits uint64
	if s == "*" {
		for v := lo; v <= hi; v++ {
			bits |= 1 << uint(v)
		}
		return bits, true, nil
	}
	for _, part := range strings.Split(s, ",") {
		if part == "" {
			return 0, false, fmt.Errorf("空字段项 %q", s)
		}
		base, step := part, 1
		if i := strings.Index(part, "/"); i >= 0 {
			base = part[:i]
			n, err := strconv.Atoi(part[i+1:])
			if err != nil || n < 1 || n > hi-lo+1 {
				return 0, false, fmt.Errorf("无效步长 %q", part)
			}
			step = n
		}
		loV, hiV := lo, hi
		switch {
		case base == "*":
		case strings.Contains(base, "-"):
			i := strings.Index(base, "-")
			a, err1 := fieldValue(base[:i], names)
			b, err2 := fieldValue(base[i+1:], names)
			if err1 != nil || err2 != nil || a > b || a < lo || b > hi {
				return 0, false, fmt.Errorf("无效范围 %q", base)
			}
			loV, hiV = a, b
		default:
			v, err := fieldValue(base, names)
			if err != nil || v < lo || v > hi {
				return 0, false, fmt.Errorf("无效取值 %q", base)
			}
			if !strings.Contains(part, "/") {
				loV, hiV = v, v
			} else {
				loV, hiV = v, hi
			}
		}
		for v := loV; v <= hiV; v += step {
			bits |= 1 << uint(v)
		}
	}
	return bits, false, nil
}

func fieldValue(tok string, names bool) (int, error) {
	if names {
		if v, ok := cronNames[strings.ToLower(tok)]; ok {
			return v, nil
		}
	}
	v, err := strconv.Atoi(tok)
	if err != nil {
		return 0, fmt.Errorf("无效取值 %q", tok)
	}
	return v, nil
}

func cronNext(expr string, after time.Time, loc *time.Location) (time.Time, bool) {
	if loc == nil {
		loc = China
	}
	c, err := parseCron(expr)
	if err != nil {
		return time.Time{}, false
	}
	// First whole minute strictly after `after`.
	t := after.In(loc)
	scan := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, loc).Add(time.Minute)
	day := time.Date(scan.Year(), scan.Month(), scan.Day(), 0, 0, 0, 0, loc)
	limit := day.AddDate(0, 0, cronHorizon)
	for day.Before(limit) {
		if c.dayMatch(day) {
			start := scan
			if start.Before(day) {
				start = day
			}
			stop := day.AddDate(0, 0, 1)
			for m := start; m.Before(stop); m = m.Add(time.Minute) {
				if c.minMatch(m) {
					return m, true
				}
			}
		}
		day = day.AddDate(0, 0, 1)
		scan = day
	}
	return time.Time{}, false
}

func bit(b uint64, v int) bool { return b&(1<<uint(v)) != 0 }

func (c cronSpec) dayMatch(t time.Time) bool {
	if !bit(c.month, int(t.Month())) {
		return false
	}
	domOK := c.domAny || bit(c.dom, t.Day())
	dowOK := c.dowAny || bit(uint64(c.dow), int(t.Weekday()))
	switch {
	case c.domAny && c.dowAny:
		return true
	case c.domAny:
		return dowOK
	case c.dowAny:
		return domOK
	default:
		// POSIX cron: restricted dom and dow match on either.
		return domOK || dowOK
	}
}

func (c cronSpec) minMatch(t time.Time) bool {
	return bit(c.hour, t.Hour()) && bit(c.min, t.Minute()) && c.dayMatch(t)
}
