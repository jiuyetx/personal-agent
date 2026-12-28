// Package notify defines the channel-neutral proactive push contract. Callers
// describe a sanitized, already-truncated notice; providers (Bark today) own
// transport, retry and dedup. device_key and other credentials never appear in
// Notice — they live in provider configuration only.
package notify

import "context"

// Level mirrors the Bark interruption levels so providers can map them
// directly; keep the set small and meaningful.
type Level string

const (
	// Passive is silent delivery: digests, daily reports, background logs.
	Passive Level = "passive"
	// Active is a regular alert: reminders fired, task progress, warnings.
	Active Level = "active"
	// TimeSensitive breaks through Focus modes: approvals, key state changes.
	TimeSensitive Level = "timeSensitive"
	// Critical bypasses mute/Do Not Disturb; reserved for outages and
	// security or money anomalies. No call site uses it yet.
	Critical Level = "critical"
)

// Notice is one proactive push. ID deduplicates retries and replayed state
// transitions inside the provider; Title and Body must already be safe to
// display — no prompts, tokens, cookies, file paths or secrets. URL, when
// set, opens an authenticated page that can show the full plaintext.
type Notice struct {
	ID    string `json:"id"`
	Level Level  `json:"level"`
	Title string `json:"title"`
	Body  string `json:"body"`
	URL   string `json:"url,omitempty"`
	// TTL bounds how long an undelivered notice stays relevant, in seconds.
	// Zero lets the provider pick its default.
	TTL int `json:"ttl,omitempty"`
}

// Notifier delivers one notice. Implementations must be safe for concurrent
// use, bounded in time, and treat delivery as best-effort: a nil error means
// the provider accepted the notice, not that the phone displayed it.
type Notifier interface {
	Push(ctx context.Context, n Notice) error
}

// AfterFunc is a convenience for callers that must not block their event
// loop on provider I/O.
type AfterFunc func(ctx context.Context, n Notice)
