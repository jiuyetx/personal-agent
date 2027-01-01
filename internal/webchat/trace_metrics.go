package webchat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"personal-agent/internal/budget"
	"personal-agent/internal/modeltrace"
	"personal-agent/internal/observe"
	"personal-agent/internal/policy"
)

const (
	traceEntryChat            = "chat"
	traceEntryScheduledPrompt = "scheduled_prompt"
	traceEntryTaskAction      = "task_action"
	traceEntryUnknown         = "unknown"

	traceStreamSSE     = "sse"
	traceStreamJSON    = "json"
	traceStreamUnknown = "unknown"

	streamErrorWriteFailed        = "write_failed"
	streamErrorClientDisconnected = "client_disconnected"

	errorKindTimeout         = "timeout"
	errorKindCancelled       = "cancelled"
	errorKindBusy            = "busy"
	errorKindBudget          = "budget"
	errorKindUpstream        = "upstream"
	errorKindNotReady        = "not_ready"
	errorKindInterrupted     = "interrupted"
	errorKindPolicyDenied    = "policy_denied"
	errorKindTaskFailed      = "task_failed"
	errorKindStreamFailed    = "stream_failed"
	errorKindInternal        = "internal"
	errorKindInvalid         = "invalid"
	errorKindUnauthenticated = "unauthenticated"
	errorKindForbidden       = "forbidden"
	errorKindNotFound        = "not_found"
	errorKindConflict        = "conflict"

	maxTraceLineBytes = 4 << 20 // 4 MiB per JSONL line
	slowThresholdUS   = 5 * 1_000_000
	defaultTraceLimit = 100
	maxTraceLimit     = 500
	maxTraceWindow    = 7 * 24 * time.Hour
)

func streamErrorFor(reqCtx context.Context, stream *eventStream) string {
	if reqCtx != nil && reqCtx.Err() != nil {
		return streamErrorClientDisconnected
	}
	if stream != nil && stream.hasFailed() {
		return streamErrorWriteFailed
	}
	return streamErrorWriteFailed
}

func validEntry(v string) bool {
	switch v {
	case traceEntryChat, traceEntryScheduledPrompt, traceEntryTaskAction, traceEntryUnknown:
		return true
	}
	return false
}

func validStream(v string) bool {
	switch v {
	case traceStreamSSE, traceStreamJSON, traceStreamUnknown:
		return true
	}
	return false
}

func validOutcome(v string) bool {
	switch v {
	case "all", "error", "ok", "incomplete", "fallback", "budget", "policy_denied", "slow":
		return true
	}
	return false
}

func validErrorKind(v string) bool {
	switch v {
	case errorKindTimeout, errorKindCancelled, errorKindBusy, errorKindBudget,
		errorKindUpstream, errorKindNotReady, errorKindInterrupted,
		errorKindPolicyDenied, errorKindTaskFailed, errorKindStreamFailed,
		errorKindInternal, errorKindInvalid, errorKindUnauthenticated,
		errorKindForbidden, errorKindNotFound, errorKindConflict:
		return true
	}
	return false
}

func validStage(v string) bool {
	switch v {
	case "session", "validate", "admission", "history", "context",
		"memory", "memory.remember", "tools.loop", "tools.calendar_retry",
		"device.roundtrip", "ollama.chat", "commit", "suggestions",
		"task.plan", "task.create", "task.render", "task.verify", "task.compensate",
		"policy",
		"tool.google_calendar", "tool.device_events", "tool.google_accounts",
		"tool.gmail_search", "tool.gmail_read", "tool.gmail_digest",
		"tool.memory_search", "tool.conversation_search", "tool.knowledge_search",
		"tool.schedule_list", "tool.schedule_create", "tool.device", "tool.other":
		return true
	}
	return false
}

func validTier(v string) bool {
	switch v {
	case "primary", "fast", "codex", "codex_fast", "local":
		return true
	}
	return false
}

func validSort(v string) bool {
	switch v {
	case "recent", "slowest", "ttft_desc":
		return true
	}
	return false
}

func effectiveEntry(t trace) string {
	switch t.Entry {
	case traceEntryChat, traceEntryScheduledPrompt, traceEntryTaskAction:
		return t.Entry
	}
	return traceEntryUnknown
}

func effectiveStream(t trace) string {
	switch t.Stream {
	case traceStreamSSE, traceStreamJSON:
		return t.Stream
	}
	return traceStreamUnknown
}

func hasPolicyDeny(t *trace) bool {
	for _, d := range t.Decisions {
		if d.Effect == policy.Deny {
			return true
		}
	}
	return false
}

func hasBudgetCall(t *trace) bool {
	for _, c := range t.Calls {
		if c.Failure == "budget" {
			return true
		}
	}
	return false
}

func hasFallbackCall(t *trace) bool {
	for _, c := range t.Calls {
		if c.Fallback {
			return true
		}
	}
	return false
}

func lastFailedCallFailure(t *trace) string {
	for i := len(t.Calls) - 1; i >= 0; i-- {
		if !t.Calls[i].OK && t.Calls[i].Failure != "" {
			return t.Calls[i].Failure
		}
	}
	return ""
}

func classifyError(t *trace, err error) string {
	if t == nil || t.Status == 0 {
		return ""
	}
	if t.StreamError != "" {
		return errorKindStreamFailed
	}
	if t.TaskStatus == "failed" || t.TaskStatus == "stale" {
		return errorKindTaskFailed
	}
	if t.Status < 400 {
		return ""
	}
	if errors.Is(err, errDenied) || (t.Status == 403 && hasPolicyDeny(t)) {
		return errorKindPolicyDenied
	}
	if errors.Is(err, errBusy) {
		return errorKindBusy
	}
	if errors.Is(err, observe.ErrBudget) || errors.Is(err, budget.ErrBudget) || (t.Status == 429 && hasBudgetCall(t)) {
		return errorKindBudget
	}
	if t.Status == 429 {
		return errorKindBusy
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return errorKindTimeout
	}
	if errors.Is(err, context.Canceled) {
		return errorKindCancelled
	}
	if t.Status == 504 {
		if lastFailedCallFailure(t) == "cancelled" {
			return errorKindCancelled
		}
		return errorKindTimeout
	}
	if t.Status == 502 || errors.Is(err, errModel) {
		switch lastFailedCallFailure(t) {
		case "not_ready":
			return errorKindNotReady
		case "interrupted":
			return errorKindInterrupted
		case "timeout":
			return errorKindTimeout
		case "cancelled":
			return errorKindCancelled
		case "busy":
			return errorKindBusy
		case "budget":
			return errorKindBudget
		default:
			return errorKindUpstream
		}
	}
	switch t.Status {
	case 400:
		return errorKindInvalid
	case 401:
		return errorKindUnauthenticated
	case 403:
		return errorKindForbidden
	case 404:
		return errorKindNotFound
	case 409:
		return errorKindConflict
	default:
		return errorKindInternal
	}
}

func effectiveErrorKind(t trace) string {
	if validErrorKind(t.ErrorKind) {
		return t.ErrorKind
	}
	return classifyError(&t, nil)
}

func isErrorTrace(t trace) bool {
	if t.Status == 0 {
		return false
	}
	return t.Status >= 400 || t.TaskStatus == "failed" || t.TaskStatus == "stale" || t.StreamError != ""
}

func isOKTrace(t trace) bool {
	if t.Status == 0 || isErrorTrace(t) {
		return false
	}
	switch t.TaskStatus {
	case "pending", "rejected", "cancelled", "expired":
		return false
	}
	return true
}

func traceMaxTTFT(t trace) int64 {
	var best int64
	for _, c := range t.Calls {
		if c.TTFT > best {
			best = c.TTFT
		}
	}
	return best
}

func traceSortTTFT(t trace) int64 {
	if t.FirstAnswer > 0 {
		return t.FirstAnswer
	}
	return traceMaxTTFT(t)
}

func traceHasStage(t trace, stage string) bool {
	if stage == "policy" {
		return len(t.Decisions) > 0
	}
	for _, s := range t.Spans {
		if s.Stage == stage {
			return true
		}
	}
	return false
}

func traceHasTier(t trace, tier string) bool {
	for _, c := range t.Calls {
		if c.Tier == tier {
			return true
		}
	}
	return false
}

// Per-day read-only cache keyed by (path, size, modTime, os.SameFile). Reads
// and aggregations never acquire journal.mu so live trace writes stay unblocked.
type dayCacheEntry struct {
	info      os.FileInfo
	size      int64
	modTime   time.Time
	rows      map[string]trace
	malformed int
}

type traceFileCache struct {
	mu      sync.RWMutex
	entries map[string]dayCacheEntry
}

var globalTraceCache = &traceFileCache{entries: make(map[string]dayCacheEntry)}

func (c *traceFileCache) readDay(path string) (map[string]trace, int, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		c.mu.Lock()
		delete(c.entries, path)
		c.mu.Unlock()
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	c.mu.RLock()
	cached, ok := c.entries[path]
	c.mu.RUnlock()
	if ok && cached.size == info.Size() && cached.modTime.Equal(info.ModTime()) && os.SameFile(cached.info, info) {
		return cached.rows, cached.malformed, nil
	}
	rows, malformed, err := parseTraceFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	// Re-stat after reading so a concurrent append or replacement is not cached under stale metadata.
	if after, serr := os.Stat(path); serr == nil && after.Size() == info.Size() && after.ModTime().Equal(info.ModTime()) && os.SameFile(info, after) {
		c.mu.Lock()
		if len(c.entries) >= 64 {
			c.entries = make(map[string]dayCacheEntry)
		}
		c.entries[path] = dayCacheEntry{
			info:      info,
			size:      info.Size(),
			modTime:   info.ModTime(),
			rows:      rows,
			malformed: malformed,
		}
		c.mu.Unlock()
	}
	return rows, malformed, nil
}

// readTraceLine reads one newline-delimited line up to maxBytes. Lines longer
// than maxBytes are drained and reported as tooLong rather than aborting the file.
func readTraceLine(r *bufio.Reader, maxBytes int) (line []byte, tooLong bool, eof bool, err error) {
	var buf []byte
	for {
		frag, ferr := r.ReadSlice('\n')
		if ferr == nil {
			if tooLong {
				return nil, true, false, nil
			}
			if len(buf)+len(frag) > maxBytes {
				return nil, true, false, nil
			}
			buf = append(buf, frag...)
			return buf, false, false, nil
		}
		if errors.Is(ferr, bufio.ErrBufferFull) {
			if !tooLong {
				if len(buf)+len(frag) > maxBytes {
					tooLong = true
					buf = nil
				} else {
					buf = append(buf, frag...)
				}
			}
			continue
		}
		if errors.Is(ferr, io.EOF) {
			if tooLong {
				return nil, true, true, nil
			}
			if len(buf)+len(frag) > maxBytes {
				return nil, true, true, nil
			}
			buf = append(buf, frag...)
			return buf, false, true, nil
		}
		return nil, false, false, ferr
	}
}

func parseTraceFile(path string) (map[string]trace, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	reader := bufio.NewReaderSize(f, 64<<10)
	rows := make(map[string]trace)
	malformed := 0
	for {
		line, tooLong, eof, err := readTraceLine(reader, maxTraceLineBytes)
		if err != nil {
			return nil, 0, err
		}
		if tooLong {
			malformed++
		} else if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			var t trace
			if json.Unmarshal(trimmed, &t) != nil || !validID.MatchString(t.ID) {
				malformed++
			} else {
				rows[t.ID] = mergeTraceRecord(rows[t.ID], t)
			}
		}
		if eof {
			break
		}
	}
	return rows, malformed, nil
}

func mergeTraceRecord(prev, next trace) trace {
	if prev.ID == "" {
		return next
	}
	if prev.Status != 0 && next.Status == 0 {
		return prev
	}
	return next
}

func loadTraces(dir string, from, to time.Time, allDays bool) ([]trace, int, error) {
	var days []time.Time
	now := time.Now().UTC()
	if allDays {
		base := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		for day := retentionDays; day >= 0; day-- {
			days = append(days, base.AddDate(0, 0, -day))
		}
	} else {
		fUTC := from.UTC()
		tUTC := to.UTC()
		startDay := time.Date(fUTC.Year(), fUTC.Month(), fUTC.Day(), 0, 0, 0, 0, time.UTC)
		endDay := time.Date(tUTC.Year(), tUTC.Month(), tUTC.Day(), 0, 0, 0, 0, time.UTC)
		for d := startDay; !d.After(endDay) && len(days) <= retentionDays+1; d = d.AddDate(0, 0, 1) {
			days = append(days, d)
		}
	}
	merged := make(map[string]trace)
	malformed := 0
	for _, day := range days {
		path := filepath.Join(dir, day.Format(traceFile))
		dayRows, bad, err := globalTraceCache.readDay(path)
		if err != nil {
			return nil, 0, err
		}
		malformed += bad
		for id, row := range dayRows {
			merged[id] = mergeTraceRecord(merged[id], row)
		}
	}
	out := make([]trace, 0, len(merged))
	for _, row := range merged {
		out = append(out, row)
	}
	return out, malformed, nil
}

type traceQuery struct {
	ID            string
	Owner         int64
	Window        string
	From          time.Time
	To            time.Time
	ExplicitRange bool
	Entry         string
	Stream        string
	Outcome       string
	ErrorKind     string
	Stage         string
	Tier          string
	MinDurationMS int64
	HasMinDur     bool
	Sort          string
	Limit         int
}

func windowDuration(name string) (time.Duration, bool) {
	switch name {
	case "1h":
		return time.Hour, true
	case "6h":
		return 6 * time.Hour, true
	case "24h":
		return 24 * time.Hour, true
	case "7d":
		return 7 * 24 * time.Hour, true
	}
	return 0, false
}

func parseTraceQuery(r *http.Request, defaultWindow string, now time.Time) (traceQuery, error) {
	v, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return traceQuery{}, errInvalid
	}
	q := traceQuery{
		Window: defaultWindow,
		Sort:   "recent",
		Limit:  defaultTraceLimit,
	}
	if raw := v.Get("id"); raw != "" {
		if !validID.MatchString(raw) {
			return traceQuery{}, errInvalid
		}
		q.ID = raw
	}
	if raw := v.Get("owner"); raw != "" {
		owner, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || owner <= 0 {
			return traceQuery{}, errInvalid
		}
		q.Owner = owner
	}
	if raw := v.Get("window"); raw != "" {
		if _, ok := windowDuration(raw); !ok {
			return traceQuery{}, errInvalid
		}
		q.Window = raw
	}
	fromRaw, toRaw := v.Get("from"), v.Get("to")
	dur, _ := windowDuration(q.Window)
	if fromRaw != "" || toRaw != "" {
		q.ExplicitRange = true
		var from, to time.Time
		var err error
		if fromRaw != "" {
			from, err = time.Parse(time.RFC3339Nano, fromRaw)
			if err != nil {
				return traceQuery{}, errInvalid
			}
			from = from.UTC()
		}
		if toRaw != "" {
			to, err = time.Parse(time.RFC3339Nano, toRaw)
			if err != nil {
				return traceQuery{}, errInvalid
			}
			to = to.UTC()
		}
		if fromRaw == "" {
			from = to.Add(-dur)
		}
		if toRaw == "" {
			to = now.UTC()
		}
		span := to.Sub(from)
		if span <= 0 || span > maxTraceWindow {
			return traceQuery{}, errInvalid
		}
		q.From = from
		q.To = to
		if v.Get("window") == "" {
			q.Window = "custom"
		}
	} else {
		// Add 1ms slack when 'to' is implicit so traces recorded at the same
		// instant as 'now' still fall inside [from, to).
		q.To = now.UTC().Add(time.Millisecond)
		q.From = q.To.Add(-dur)
	}
	if raw := v.Get("entry"); raw != "" {
		if !validEntry(raw) {
			return traceQuery{}, errInvalid
		}
		q.Entry = raw
	}
	if raw := v.Get("stream"); raw != "" {
		if !validStream(raw) {
			return traceQuery{}, errInvalid
		}
		q.Stream = raw
	}
	if raw := v.Get("outcome"); raw != "" {
		if !validOutcome(raw) {
			return traceQuery{}, errInvalid
		}
		q.Outcome = raw
	}
	if raw := v.Get("error_kind"); raw != "" {
		if !validErrorKind(raw) {
			return traceQuery{}, errInvalid
		}
		q.ErrorKind = raw
	}
	if raw := v.Get("stage"); raw != "" {
		if !validStage(raw) {
			return traceQuery{}, errInvalid
		}
		q.Stage = raw
	}
	if raw := v.Get("tier"); raw != "" {
		if !validTier(raw) {
			return traceQuery{}, errInvalid
		}
		q.Tier = raw
	}
	if raw := v.Get("min_duration_ms"); raw != "" {
		ms, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || ms < 0 || ms > 86_400_000 {
			return traceQuery{}, errInvalid
		}
		q.MinDurationMS = ms
		q.HasMinDur = true
	}
	if raw := v.Get("sort"); raw != "" {
		if !validSort(raw) {
			return traceQuery{}, errInvalid
		}
		q.Sort = raw
	}
	if raw := v.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > maxTraceLimit {
			return traceQuery{}, errInvalid
		}
		q.Limit = limit
	}
	return q, nil
}

func matchesTraceQuery(t trace, q traceQuery) bool {
	if q.ID != "" {
		return t.ID == q.ID
	}
	if t.Start.Before(q.From) || !t.Start.Before(q.To) {
		return false
	}
	if q.Owner > 0 && t.Owner != q.Owner {
		return false
	}
	if q.Entry != "" && effectiveEntry(t) != q.Entry {
		return false
	}
	if q.Stream != "" && effectiveStream(t) != q.Stream {
		return false
	}
	switch q.Outcome {
	case "", "all":
	case "error":
		if !isErrorTrace(t) {
			return false
		}
	case "ok":
		if !isOKTrace(t) {
			return false
		}
	case "incomplete":
		if t.Status != 0 {
			return false
		}
	case "fallback":
		if !hasFallbackCall(&t) {
			return false
		}
	case "budget":
		if !hasBudgetCall(&t) && effectiveErrorKind(t) != errorKindBudget {
			return false
		}
	case "policy_denied":
		if !hasPolicyDeny(&t) && effectiveErrorKind(t) != errorKindPolicyDenied {
			return false
		}
	case "slow":
		if t.Status == 0 || t.Duration < slowThresholdUS {
			return false
		}
	}
	if q.ErrorKind != "" && effectiveErrorKind(t) != q.ErrorKind {
		return false
	}
	if q.Stage != "" && !traceHasStage(t, q.Stage) {
		return false
	}
	if q.Tier != "" && !traceHasTier(t, q.Tier) {
		return false
	}
	if q.HasMinDur && (t.Status == 0 || t.Duration < q.MinDurationMS*1000) {
		return false
	}
	return true
}

func loadFilteredTraces(dir string, q traceQuery) ([]trace, int, error) {
	allDays := q.ID != ""
	raw, malformed, err := loadTraces(dir, q.From, q.To, allDays)
	if err != nil {
		return nil, 0, err
	}
	filtered := make([]trace, 0, len(raw))
	for _, row := range raw {
		if matchesTraceQuery(row, q) {
			filtered = append(filtered, row)
		}
	}
	return filtered, malformed, nil
}

func queryTraces(dir string, q traceQuery) ([]trace, int, error) {
	rows, malformed, err := loadFilteredTraces(dir, q)
	if err != nil {
		return nil, 0, err
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		switch q.Sort {
		case "slowest":
			aDone, bDone := a.Status > 0, b.Status > 0
			if aDone != bDone {
				return aDone
			}
			if a.Duration != b.Duration {
				return a.Duration > b.Duration
			}
		case "ttft_desc":
			at, bt := traceSortTTFT(a), traceSortTTFT(b)
			if at != bt {
				return at > bt
			}
		}
		if !a.Start.Equal(b.Start) {
			return a.Start.After(b.Start)
		}
		return a.ID < b.ID
	})
	if len(rows) > q.Limit {
		rows = rows[:q.Limit]
	}
	return rows, malformed, nil
}

type traceMetricsResponse struct {
	Meta         traceMetricsMeta       `json:"meta"`
	Overview     traceMetricsOverview   `json:"overview"`
	Buckets      []traceMetricsBucket   `json:"buckets"`
	Breakdowns   traceMetricsBreakdowns `json:"breakdowns"`
	Slowest      []traceSlowItem        `json:"slowest"`
	RecentErrors []traceErrorItem       `json:"recent_errors"`
}

type traceMetricsMeta struct {
	Window          string    `json:"window"`
	From            time.Time `json:"from"`
	To              time.Time `json:"to"`
	GeneratedAt     time.Time `json:"generated_at"`
	BucketSeconds   int64     `json:"bucket_seconds"`
	SampleCount     int       `json:"sample_count"`
	MalformedLines  int       `json:"malformed_lines"`
	IncompleteCount int       `json:"incomplete_count"`
}

type durationSummary struct {
	P50   *int64 `json:"p50"`
	P95   *int64 `json:"p95"`
	P99   *int64 `json:"p99"`
	Max   *int64 `json:"max"`
	Avg   *int64 `json:"avg"`
	Count int    `json:"count"`
}

type latencySummary struct {
	P50      *int64   `json:"p50"`
	P95      *int64   `json:"p95"`
	P99      *int64   `json:"p99"`
	Max      *int64   `json:"max"`
	Count    int      `json:"count"`
	Coverage *float64 `json:"coverage,omitempty"`
}

type tokenSummary struct {
	Input                  int      `json:"input"`
	Output                 int      `json:"output"`
	Total                  int      `json:"total"`
	ActualCalls            int      `json:"actual_calls"`
	EstimatedCalls         int      `json:"estimated_calls"`
	CostCNY                *float64 `json:"cost_cny"`
	CostComplete           bool     `json:"cost_complete"`
	EffectiveOutputTokPerS *float64 `json:"effective_output_tok_per_s"`
	DecodeTokPerS          *float64 `json:"decode_tok_per_s"`
}

type traceMetricsOverview struct {
	Total              int             `json:"total"`
	Completed          int             `json:"completed"`
	OK                 int             `json:"ok"`
	Errors             int             `json:"errors"`
	ErrorRate          float64         `json:"error_rate"`
	Incomplete         int             `json:"incomplete"`
	StreamErrors       int             `json:"stream_errors"`
	DurationUS         durationSummary `json:"duration_us"`
	FirstAnswerUS      latencySummary  `json:"first_answer_us"`
	ModelTTFTUS        latencySummary  `json:"model_ttft_us"`
	FallbackCount      int             `json:"fallback_count"`
	FallbackRate       float64         `json:"fallback_rate"`
	BudgetBlockedCount int             `json:"budget_blocked_count"`
	PolicyDeniedCount  int             `json:"policy_denied_count"`
	Tokens             tokenSummary    `json:"tokens"`
}

type traceMetricsBucket struct {
	Start            time.Time `json:"start"`
	End              time.Time `json:"end"`
	Total            int       `json:"total"`
	Errors           int       `json:"errors"`
	ErrorRate        float64   `json:"error_rate"`
	P95DurationUS    *int64    `json:"p95_duration_us"`
	P95FirstAnswerUS *int64    `json:"p95_first_answer_us"`
	P95TTFTUS        *int64    `json:"p95_ttft_us"`
	FallbackCount    int       `json:"fallback_count"`
	BudgetCount      int       `json:"budget_count"`
}

type traceMetricsBreakdowns struct {
	Errors    []errorBreakdown    `json:"errors"`
	Stages    []stageBreakdown    `json:"stages"`
	Tiers     []tierBreakdown     `json:"tiers"`
	RelayHops []relayHopBreakdown `json:"relay_hops"`
	Entries   []entryBreakdown    `json:"entries"`
}

type errorBreakdown struct {
	Kind          string  `json:"kind"`
	Count         int     `json:"count"`
	Share         float64 `json:"share"`
	LatestTraceID string  `json:"latest_trace_id"`
}

type stageBreakdown struct {
	Stage      string  `json:"stage"`
	Count      int     `json:"count"`
	ErrorCount int     `json:"error_count"`
	ErrorRate  float64 `json:"error_rate"`
	P50US      *int64  `json:"p50_us"`
	P95US      *int64  `json:"p95_us"`
	MaxUS      *int64  `json:"max_us"`
}

type tierBreakdown struct {
	Tier            string   `json:"tier"`
	Calls           int      `json:"calls"`
	ErrorCount      int      `json:"error_count"`
	ErrorRate       float64  `json:"error_rate"`
	P50DurationUS   *int64   `json:"p50_duration_us"`
	P95DurationUS   *int64   `json:"p95_duration_us"`
	P50TTFTUS       *int64   `json:"p50_ttft_us"`
	P95TTFTUS       *int64   `json:"p95_ttft_us"`
	P95LoadUS       *int64   `json:"p95_load_us,omitempty"`
	P95PromptEvalUS *int64   `json:"p95_prompt_eval_us,omitempty"`
	P95EvalUS       *int64   `json:"p95_eval_us,omitempty"`
	DecodeTokPerS   *float64 `json:"decode_tok_per_s,omitempty"`
	FallbackCount   int      `json:"fallback_count"`
	OutputTokens    int      `json:"output_tokens"`
	CostCNY         *float64 `json:"cost_cny"`
}

type hopCodeCount struct {
	Code  string `json:"code"`
	Count int    `json:"count"`
}

type relayHopBreakdown struct {
	Hop           string         `json:"hop"`
	Calls         int            `json:"calls"`
	ErrorCount    int            `json:"error_count"`
	ErrorRate     float64        `json:"error_rate"`
	P95DurationUS *int64         `json:"p95_duration_us"`
	TopCodes      []hopCodeCount `json:"top_codes"`
}

type entryBreakdown struct {
	Entry         string  `json:"entry"`
	Total         int     `json:"total"`
	Errors        int     `json:"errors"`
	ErrorRate     float64 `json:"error_rate"`
	P95DurationUS *int64  `json:"p95_duration_us"`
}

type traceSlowItem struct {
	TraceID       string    `json:"trace_id"`
	Start         time.Time `json:"start"`
	Entry         string    `json:"entry"`
	Status        int       `json:"status"`
	ErrorKind     string    `json:"error_kind,omitempty"`
	DurationUS    int64     `json:"duration_us"`
	FirstAnswerUS int64     `json:"first_answer_us,omitempty"`
	MaxTTFTUS     int64     `json:"max_ttft_us,omitempty"`
	SlowestStage  string    `json:"slowest_stage,omitempty"`
	Fallback      bool      `json:"fallback,omitempty"`
}

type traceErrorItem struct {
	TraceID     string    `json:"trace_id"`
	Start       time.Time `json:"start"`
	Entry       string    `json:"entry"`
	Status      int       `json:"status"`
	ErrorKind   string    `json:"error_kind"`
	FailedStage string    `json:"failed_stage,omitempty"`
	DurationUS  int64     `json:"duration_us"`
}

// nearestRank returns the deterministic ceil(n*p) quantile on an ascending slice.
func nearestRank(sorted []int64, p float64) *int64 {
	n := len(sorted)
	if n == 0 {
		return nil
	}
	idx := int(math.Ceil(float64(n)*p)) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= n {
		idx = n - 1
	}
	v := sorted[idx]
	return &v
}

func summarizeDuration(samples []int64) durationSummary {
	out := durationSummary{Count: len(samples)}
	if len(samples) == 0 {
		return out
	}
	sorted := append([]int64(nil), samples...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	out.P50 = nearestRank(sorted, 0.50)
	out.P95 = nearestRank(sorted, 0.95)
	out.P99 = nearestRank(sorted, 0.99)
	maxV := sorted[len(sorted)-1]
	out.Max = &maxV
	var sum int64
	for _, v := range sorted {
		sum += v
	}
	avg := sum / int64(len(sorted))
	out.Avg = &avg
	return out
}

func summarizeLatency(samples []int64, coverage *float64) latencySummary {
	out := latencySummary{Count: len(samples), Coverage: coverage}
	if len(samples) == 0 {
		return out
	}
	sorted := append([]int64(nil), samples...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	out.P50 = nearestRank(sorted, 0.50)
	out.P95 = nearestRank(sorted, 0.95)
	out.P99 = nearestRank(sorted, 0.99)
	maxV := sorted[len(sorted)-1]
	out.Max = &maxV
	return out
}

func chooseBucketDuration(q traceQuery) time.Duration {
	if !q.ExplicitRange {
		switch q.Window {
		case "1h":
			return 5 * time.Minute
		case "6h":
			return 15 * time.Minute
		case "24h":
			return time.Hour
		case "7d":
			return 6 * time.Hour
		}
	}
	span := q.To.Sub(q.From)
	candidates := []time.Duration{
		time.Minute,
		5 * time.Minute,
		15 * time.Minute,
		30 * time.Minute,
		time.Hour,
		2 * time.Hour,
		4 * time.Hour,
		6 * time.Hour,
		12 * time.Hour,
		24 * time.Hour,
	}
	for _, d := range candidates {
		if int(math.Ceil(float64(span)/float64(d))) <= 60 {
			return d
		}
	}
	return 24 * time.Hour
}

func slowestStageOf(t trace) string {
	bestStage := ""
	var bestDur int64 = -1
	for _, s := range t.Spans {
		if s.Duration > bestDur {
			bestDur = s.Duration
			bestStage = s.Stage
		}
	}
	return bestStage
}

func failedStageOf(t trace) string {
	for _, s := range t.Spans {
		if !s.OK {
			return s.Stage
		}
	}
	if hasPolicyDeny(&t) {
		return "policy"
	}
	return ""
}

func computeTraceMetrics(rows []trace, malformed int, q traceQuery, now time.Time) traceMetricsResponse {
	bucketDur := chooseBucketDuration(q)
	span := q.To.Sub(q.From)
	bucketCount := max(1, int(math.Ceil(float64(span)/float64(bucketDur))))

	type bucketAccum struct {
		start        time.Time
		end          time.Time
		total        int
		completed    int
		errors       int
		durations    []int64
		firstAnswers []int64
		ttfts        []int64
		fallbacks    int
		budgets      int
	}
	bucketAcc := make([]bucketAccum, bucketCount)
	for i := 0; i < bucketCount; i++ {
		bStart := q.From.Add(time.Duration(i) * bucketDur)
		bEnd := bStart.Add(bucketDur)
		if bEnd.After(q.To) || i == bucketCount-1 {
			bEnd = q.To
		}
		bucketAcc[i] = bucketAccum{start: bStart, end: bEnd}
	}

	var durations []int64
	var firstAnswers []int64
	var modelTTFTs []int64

	type errAccum struct {
		count    int
		latestAt time.Time
		latestID string
	}
	errMap := make(map[string]*errAccum)

	type stageAccum struct {
		count     int
		errors    int
		durations []int64
	}
	stageMap := make(map[string]*stageAccum)

	type tierAccum struct {
		calls           int
		errors          int
		durations       []int64
		ttfts           []int64
		loads           []int64
		promptEvals     []int64
		evals           []int64
		decodeOutTokens int64
		decodeEvalUS    int64
		fallbacks       int
		outTokens       int
		costSum         float64
		priced          int
	}
	tierMap := make(map[string]*tierAccum)

	type hopAccum struct {
		calls     int
		errors    int
		durations []int64
		codes     map[string]int
	}
	hopOrder := []string{"link", "relay", "ollama"}
	hopMap := make(map[string]*hopAccum, 3)
	for _, h := range hopOrder {
		hopMap[h] = &hopAccum{codes: make(map[string]int)}
	}

	type entryAccum struct {
		total     int
		completed int
		errors    int
		durations []int64
	}
	entryMap := make(map[string]*entryAccum)

	var (
		total              = len(rows)
		completed          int
		okCount            int
		errorCount         int
		incompleteCount    int
		streamErrorCount   int
		fallbackTraces     int
		tracesWithCalls    int
		budgetBlockedCount int
		policyDeniedCount  int
		nonBudgetCalls     int
		tokInput           int
		tokOutput          int
		actualCalls        int
		estimatedCalls     int
		costSum            float64
		pricedCalls        int
		actualOutTokens    int64
		actualOutDurUS     int64
		decodeOutTokens    int64
		decodeEvalUS       int64
	)

	completedRows := make([]trace, 0, len(rows))
	errorRows := make([]trace, 0)

	for _, row := range rows {
		entry := effectiveEntry(row)
		ea := entryMap[entry]
		if ea == nil {
			ea = &entryAccum{}
			entryMap[entry] = ea
		}
		ea.total++

		var ba *bucketAccum
		if !row.Start.Before(q.From) && row.Start.Before(q.To) {
			idx := int(row.Start.Sub(q.From) / bucketDur)
			if idx >= bucketCount {
				idx = bucketCount - 1
			}
			ba = &bucketAcc[idx]
			ba.total++
		}

		isErr := isErrorTrace(row)
		if row.Status == 0 {
			incompleteCount++
		} else {
			completed++
			completedRows = append(completedRows, row)
			durations = append(durations, row.Duration)
			ea.completed++
			ea.durations = append(ea.durations, row.Duration)
			if ba != nil {
				ba.completed++
				ba.durations = append(ba.durations, row.Duration)
			}
			if isErr {
				errorCount++
				errorRows = append(errorRows, row)
				ea.errors++
				if ba != nil {
					ba.errors++
				}
				kind := effectiveErrorKind(row)
				if kind == "" {
					kind = errorKindInternal
				}
				acc := errMap[kind]
				if acc == nil {
					acc = &errAccum{}
					errMap[kind] = acc
				}
				acc.count++
				if acc.latestID == "" || row.Start.After(acc.latestAt) {
					acc.latestAt = row.Start
					acc.latestID = row.ID
				}
			} else if isOKTrace(row) {
				okCount++
			}
		}

		if row.StreamError != "" {
			streamErrorCount++
		}
		if row.FirstAnswer > 0 {
			firstAnswers = append(firstAnswers, row.FirstAnswer)
			if ba != nil {
				ba.firstAnswers = append(ba.firstAnswers, row.FirstAnswer)
			}
		}
		if len(row.Calls) > 0 {
			tracesWithCalls++
		}
		if hasFallbackCall(&row) {
			fallbackTraces++
			if ba != nil {
				ba.fallbacks++
			}
		}
		if hasBudgetCall(&row) || effectiveErrorKind(row) == errorKindBudget {
			budgetBlockedCount++
			if ba != nil {
				ba.budgets++
			}
		}
		if hasPolicyDeny(&row) || effectiveErrorKind(row) == errorKindPolicyDenied {
			policyDeniedCount++
		}

		for _, sp := range row.Spans {
			sa := stageMap[sp.Stage]
			if sa == nil {
				sa = &stageAccum{}
				stageMap[sp.Stage] = sa
			}
			sa.count++
			if !sp.OK {
				sa.errors++
			}
			sa.durations = append(sa.durations, sp.Duration)
		}
		for _, dec := range row.Decisions {
			sa := stageMap["policy"]
			if sa == nil {
				sa = &stageAccum{}
				stageMap["policy"] = sa
			}
			sa.count++
			if dec.Effect == policy.Deny {
				sa.errors++
			}
			sa.durations = append(sa.durations, dec.Duration)
		}

		for _, c := range row.Calls {
			tier := c.Tier
			if tier == "" {
				tier = "primary"
			}
			ta := tierMap[tier]
			if ta == nil {
				ta = &tierAccum{}
				tierMap[tier] = ta
			}
			ta.calls++
			if !c.OK {
				ta.errors++
			}
			ta.durations = append(ta.durations, c.Duration)
			if c.TTFT > 0 {
				ta.ttfts = append(ta.ttfts, c.TTFT)
				modelTTFTs = append(modelTTFTs, c.TTFT)
				if ba != nil {
					ba.ttfts = append(ba.ttfts, c.TTFT)
				}
			}
			if c.LoadUS > 0 {
				ta.loads = append(ta.loads, c.LoadUS)
			}
			if c.PromptEvalUS > 0 {
				ta.promptEvals = append(ta.promptEvals, c.PromptEvalUS)
			}
			if c.EvalUS > 0 {
				ta.evals = append(ta.evals, c.EvalUS)
			}
			if c.Fallback {
				ta.fallbacks++
			}
			if c.Failure != "budget" {
				nonBudgetCalls++
				tokInput += c.Input
				tokOutput += c.Output
				ta.outTokens += c.Output
				if c.Estimated {
					estimatedCalls++
				} else {
					actualCalls++
					if c.Output > 0 && c.Duration > 0 {
						actualOutTokens += int64(c.Output)
						actualOutDurUS += c.Duration
					}
					if c.Output > 0 && c.EvalUS > 0 {
						decodeOutTokens += int64(c.Output)
						decodeEvalUS += c.EvalUS
						ta.decodeOutTokens += int64(c.Output)
						ta.decodeEvalUS += c.EvalUS
					}
				}
				if c.Cost != nil && !math.IsNaN(*c.Cost) && !math.IsInf(*c.Cost, 0) {
					costSum += *c.Cost
					pricedCalls++
					ta.costSum += *c.Cost
					ta.priced++
				}
			}
			if c.Path != nil {
				recordHop := func(name string, hop *modeltrace.Result) {
					if hop == nil {
						return
					}
					ha := hopMap[name]
					ha.calls++
					if hop.Code != "ok" {
						ha.errors++
						code := hop.Code
						if code == "" {
							code = "unknown"
						}
						ha.codes[code]++
					}
					ha.durations = append(ha.durations, hop.Duration)
				}
				recordHop("link", c.Path.Link)
				recordHop("relay", c.Path.Relay)
				recordHop("ollama", c.Path.Ollama)
			}
		}
	}

	var errorRate float64
	if completed > 0 {
		errorRate = float64(errorCount) / float64(completed)
	}
	var fallbackRate float64
	if tracesWithCalls > 0 {
		fallbackRate = float64(fallbackTraces) / float64(tracesWithCalls)
	}
	var firstAnswerCov float64
	if completed > 0 {
		firstAnswerCov = float64(len(firstAnswers)) / float64(completed)
	}
	var modelTTFTCov float64
	if nonBudgetCalls > 0 {
		modelTTFTCov = float64(len(modelTTFTs)) / float64(nonBudgetCalls)
	}

	var totalCostPtr *float64
	if pricedCalls > 0 {
		v := costSum
		totalCostPtr = &v
	}
	var tokPerS *float64
	if actualOutDurUS > 0 && actualOutTokens > 0 {
		v := float64(actualOutTokens) / (float64(actualOutDurUS) / 1e6)
		tokPerS = &v
	}
	var decodeTokPerS *float64
	if decodeEvalUS > 0 && decodeOutTokens > 0 {
		v := float64(decodeOutTokens) / (float64(decodeEvalUS) / 1e6)
		decodeTokPerS = &v
	}

	buckets := make([]traceMetricsBucket, bucketCount)
	for i, ba := range bucketAcc {
		var br float64
		if ba.completed > 0 {
			br = float64(ba.errors) / float64(ba.completed)
		}
		sort.Slice(ba.durations, func(a, b int) bool { return ba.durations[a] < ba.durations[b] })
		sort.Slice(ba.firstAnswers, func(a, b int) bool { return ba.firstAnswers[a] < ba.firstAnswers[b] })
		sort.Slice(ba.ttfts, func(a, b int) bool { return ba.ttfts[a] < ba.ttfts[b] })
		buckets[i] = traceMetricsBucket{
			Start:            ba.start.UTC(),
			End:              ba.end.UTC(),
			Total:            ba.total,
			Errors:           ba.errors,
			ErrorRate:        br,
			P95DurationUS:    nearestRank(ba.durations, 0.95),
			P95FirstAnswerUS: nearestRank(ba.firstAnswers, 0.95),
			P95TTFTUS:        nearestRank(ba.ttfts, 0.95),
			FallbackCount:    ba.fallbacks,
			BudgetCount:      ba.budgets,
		}
	}

	errList := make([]errorBreakdown, 0, len(errMap))
	for kind, acc := range errMap {
		var share float64
		if errorCount > 0 {
			share = float64(acc.count) / float64(errorCount)
		}
		errList = append(errList, errorBreakdown{
			Kind:          kind,
			Count:         acc.count,
			Share:         share,
			LatestTraceID: acc.latestID,
		})
	}
	sort.Slice(errList, func(i, j int) bool {
		if errList[i].Count != errList[j].Count {
			return errList[i].Count > errList[j].Count
		}
		return errList[i].Kind < errList[j].Kind
	})

	stageList := make([]stageBreakdown, 0, len(stageMap))
	for name, sa := range stageMap {
		sort.Slice(sa.durations, func(i, j int) bool { return sa.durations[i] < sa.durations[j] })
		var maxV *int64
		if len(sa.durations) > 0 {
			m := sa.durations[len(sa.durations)-1]
			maxV = &m
		}
		var rate float64
		if sa.count > 0 {
			rate = float64(sa.errors) / float64(sa.count)
		}
		stageList = append(stageList, stageBreakdown{
			Stage:      name,
			Count:      sa.count,
			ErrorCount: sa.errors,
			ErrorRate:  rate,
			P50US:      nearestRank(sa.durations, 0.50),
			P95US:      nearestRank(sa.durations, 0.95),
			MaxUS:      maxV,
		})
	}
	sort.Slice(stageList, func(i, j int) bool {
		var pi, pj int64
		if stageList[i].P95US != nil {
			pi = *stageList[i].P95US
		}
		if stageList[j].P95US != nil {
			pj = *stageList[j].P95US
		}
		if pi != pj {
			return pi > pj
		}
		return stageList[i].Stage < stageList[j].Stage
	})

	tierList := make([]tierBreakdown, 0, len(tierMap))
	for name, ta := range tierMap {
		sort.Slice(ta.durations, func(i, j int) bool { return ta.durations[i] < ta.durations[j] })
		sort.Slice(ta.ttfts, func(i, j int) bool { return ta.ttfts[i] < ta.ttfts[j] })
		sort.Slice(ta.loads, func(i, j int) bool { return ta.loads[i] < ta.loads[j] })
		sort.Slice(ta.promptEvals, func(i, j int) bool { return ta.promptEvals[i] < ta.promptEvals[j] })
		sort.Slice(ta.evals, func(i, j int) bool { return ta.evals[i] < ta.evals[j] })
		var rate float64
		if ta.calls > 0 {
			rate = float64(ta.errors) / float64(ta.calls)
		}
		var costPtr *float64
		if ta.priced > 0 {
			v := ta.costSum
			costPtr = &v
		}
		var tierDecodeTokPerS *float64
		if ta.decodeEvalUS > 0 && ta.decodeOutTokens > 0 {
			v := float64(ta.decodeOutTokens) / (float64(ta.decodeEvalUS) / 1e6)
			tierDecodeTokPerS = &v
		}
		tierList = append(tierList, tierBreakdown{
			Tier:            name,
			Calls:           ta.calls,
			ErrorCount:      ta.errors,
			ErrorRate:       rate,
			P50DurationUS:   nearestRank(ta.durations, 0.50),
			P95DurationUS:   nearestRank(ta.durations, 0.95),
			P50TTFTUS:       nearestRank(ta.ttfts, 0.50),
			P95TTFTUS:       nearestRank(ta.ttfts, 0.95),
			P95LoadUS:       nearestRank(ta.loads, 0.95),
			P95PromptEvalUS: nearestRank(ta.promptEvals, 0.95),
			P95EvalUS:       nearestRank(ta.evals, 0.95),
			DecodeTokPerS:   tierDecodeTokPerS,
			FallbackCount:   ta.fallbacks,
			OutputTokens:    ta.outTokens,
			CostCNY:         costPtr,
		})
	}
	sort.Slice(tierList, func(i, j int) bool {
		if tierList[i].Calls != tierList[j].Calls {
			return tierList[i].Calls > tierList[j].Calls
		}
		return tierList[i].Tier < tierList[j].Tier
	})

	hopList := make([]relayHopBreakdown, 0, len(hopOrder))
	for _, name := range hopOrder {
		ha := hopMap[name]
		sort.Slice(ha.durations, func(i, j int) bool { return ha.durations[i] < ha.durations[j] })
		var rate float64
		if ha.calls > 0 {
			rate = float64(ha.errors) / float64(ha.calls)
		}
		codes := make([]hopCodeCount, 0, len(ha.codes))
		for code, count := range ha.codes {
			codes = append(codes, hopCodeCount{Code: code, Count: count})
		}
		sort.Slice(codes, func(i, j int) bool {
			if codes[i].Count != codes[j].Count {
				return codes[i].Count > codes[j].Count
			}
			return codes[i].Code < codes[j].Code
		})
		if len(codes) > 5 {
			codes = codes[:5]
		}
		hopList = append(hopList, relayHopBreakdown{
			Hop:           name,
			Calls:         ha.calls,
			ErrorCount:    ha.errors,
			ErrorRate:     rate,
			P95DurationUS: nearestRank(ha.durations, 0.95),
			TopCodes:      codes,
		})
	}

	entryList := make([]entryBreakdown, 0, len(entryMap))
	for name, ea := range entryMap {
		sort.Slice(ea.durations, func(i, j int) bool { return ea.durations[i] < ea.durations[j] })
		var rate float64
		if ea.completed > 0 {
			rate = float64(ea.errors) / float64(ea.completed)
		}
		entryList = append(entryList, entryBreakdown{
			Entry:         name,
			Total:         ea.total,
			Errors:        ea.errors,
			ErrorRate:     rate,
			P95DurationUS: nearestRank(ea.durations, 0.95),
		})
	}
	sort.Slice(entryList, func(i, j int) bool {
		if entryList[i].Total != entryList[j].Total {
			return entryList[i].Total > entryList[j].Total
		}
		return entryList[i].Entry < entryList[j].Entry
	})

	sort.Slice(completedRows, func(i, j int) bool {
		if completedRows[i].Duration != completedRows[j].Duration {
			return completedRows[i].Duration > completedRows[j].Duration
		}
		if !completedRows[i].Start.Equal(completedRows[j].Start) {
			return completedRows[i].Start.After(completedRows[j].Start)
		}
		return completedRows[i].ID < completedRows[j].ID
	})
	slowLimit := min(10, len(completedRows))
	slowest := make([]traceSlowItem, 0, slowLimit)
	for _, row := range completedRows[:slowLimit] {
		slowest = append(slowest, traceSlowItem{
			TraceID:       row.ID,
			Start:         row.Start.UTC(),
			Entry:         effectiveEntry(row),
			Status:        row.Status,
			ErrorKind:     effectiveErrorKind(row),
			DurationUS:    row.Duration,
			FirstAnswerUS: row.FirstAnswer,
			MaxTTFTUS:     traceMaxTTFT(row),
			SlowestStage:  slowestStageOf(row),
			Fallback:      hasFallbackCall(&row),
		})
	}

	sort.Slice(errorRows, func(i, j int) bool {
		if !errorRows[i].Start.Equal(errorRows[j].Start) {
			return errorRows[i].Start.After(errorRows[j].Start)
		}
		return errorRows[i].ID < errorRows[j].ID
	})
	errLimit := min(10, len(errorRows))
	recentErrors := make([]traceErrorItem, 0, errLimit)
	for _, row := range errorRows[:errLimit] {
		kind := effectiveErrorKind(row)
		if kind == "" {
			kind = errorKindInternal
		}
		recentErrors = append(recentErrors, traceErrorItem{
			TraceID:     row.ID,
			Start:       row.Start.UTC(),
			Entry:       effectiveEntry(row),
			Status:      row.Status,
			ErrorKind:   kind,
			FailedStage: failedStageOf(row),
			DurationUS:  row.Duration,
		})
	}

	return traceMetricsResponse{
		Meta: traceMetricsMeta{
			Window:          q.Window,
			From:            q.From.UTC(),
			To:              q.To.UTC(),
			GeneratedAt:     now.UTC(),
			BucketSeconds:   int64(bucketDur / time.Second),
			SampleCount:     total,
			MalformedLines:  malformed,
			IncompleteCount: incompleteCount,
		},
		Overview: traceMetricsOverview{
			Total:              total,
			Completed:          completed,
			OK:                 okCount,
			Errors:             errorCount,
			ErrorRate:          errorRate,
			Incomplete:         incompleteCount,
			StreamErrors:       streamErrorCount,
			DurationUS:         summarizeDuration(durations),
			FirstAnswerUS:      summarizeLatency(firstAnswers, &firstAnswerCov),
			ModelTTFTUS:        summarizeLatency(modelTTFTs, &modelTTFTCov),
			FallbackCount:      fallbackTraces,
			FallbackRate:       fallbackRate,
			BudgetBlockedCount: budgetBlockedCount,
			PolicyDeniedCount:  policyDeniedCount,
			Tokens: tokenSummary{
				Input:                  tokInput,
				Output:                 tokOutput,
				Total:                  tokInput + tokOutput,
				ActualCalls:            actualCalls,
				EstimatedCalls:         estimatedCalls,
				CostCNY:                totalCostPtr,
				CostComplete:           nonBudgetCalls > 0 && pricedCalls == nonBudgetCalls,
				EffectiveOutputTokPerS: tokPerS,
				DecodeTokPerS:          decodeTokPerS,
			},
		},
		Buckets: buckets,
		Breakdowns: traceMetricsBreakdowns{
			Errors:    errList,
			Stages:    stageList,
			Tiers:     tierList,
			RelayHops: hopList,
			Entries:   entryList,
		},
		Slowest:      slowest,
		RecentErrors: recentErrors,
	}
}
