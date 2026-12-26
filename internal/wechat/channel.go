package wechat

import (
	"context"
	"time"
)

// channel abstracts the transport differences between WeChat (iLink) and
// Telegram so the bot core — dedup, outbox retries, command routing, cloud
// dispatch — stays channel-neutral. One interface, two implementations:
// wechatChannel (channel_wechat.go) and tgChannel (channel_telegram.go).
type channel interface {
	// name is the user-facing channel label ("微信", "Telegram").
	name() string
	// traceSource is the observe source tag ("wechat", "telegram").
	traceSource() string
	// pushReady reports whether proactive pushes (digest, dataops alerts)
	// can reach the owner.
	pushReady() bool
	// serve runs the channel's poll loop and event loop.
	serve(ctx context.Context) error
	// acceptUpdate normalizes one raw transport update and routes it through
	// the shared inbound pipeline (Seen dedup, markSeen, command routing).
	acceptUpdate(ctx context.Context, raw any) error
	// send delivers one outbox entry. Channel pacing and transport errors
	// (expired, errTGAuth, *tgRateLimit) propagate to flush unchanged.
	send(ctx context.Context, d delivery, text string) error
	// retryDelay reports the channel-mandated delay for a failed send
	// (Telegram retry_after); ok=false falls back to the generic backoff.
	retryDelay(err error) (delay time.Duration, ok bool)
	// stream wraps ctx with an ephemeral preview sink for streamed model
	// output when the channel supports it; the returned streamPreview is nil
	// for channels without one and must be stopped by the caller.
	stream(ctx context.Context) (context.Context, streamPreview)
	// cloudQueue names the RabbitMQ queue and Redis leader lock used in
	// cloud (PA_CLOUD) mode.
	cloudQueue() (queue, lock string)
}

// streamPreview is an ephemeral streaming draft; stop flushes and releases it.
type streamPreview interface{ stop() }

// transport resolves the channel for this bot. Run and RunTelegram set b.ch;
// tests and derived worker bots fall back to the runtime fields, preserving
// the historical b.tg != nil selection exactly once.
func (b *bot) transport() channel {
	if b.ch != nil {
		return b.ch
	}
	if b.tg != nil {
		return tgChannel{b: b}
	}
	return wechatChannel{b: b}
}
