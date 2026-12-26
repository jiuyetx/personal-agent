package wechat

import (
	"context"
	"strconv"
	"time"

	"personal-agent/internal/chat"
)

// tgChannel is the Telegram Bot API transport: getUpdates polling with
// persisted offsets, one-message-per-second pacing, retry_after rate limits,
// and ephemeral sendMessageDraft previews for streamed answers.
type tgChannel struct{ b *bot }

func (c tgChannel) name() string        { return "Telegram" }
func (c tgChannel) traceSource() string { return "telegram" }

// pushReady: Telegram only needs a bound chat; no reply context token.
func (c tgChannel) pushReady() bool { return c.b.TG != nil && c.b.TG.ChatID != "" }

func (c tgChannel) serve(ctx context.Context) error { return c.b.serveTG(ctx) }

// acceptUpdate normalizes a Bot API update: first private /start binds the
// owner chat, everything else is filtered to the bound chat before entering
// the shared inbound pipeline.
func (c tgChannel) acceptUpdate(ctx context.Context, raw any) error {
	u, ok := raw.(tgUpdate)
	if !ok {
		return nil
	}
	return c.b.handleTGUpdate(ctx, u)
}

// send delivers one outbox segment through the paced sendMessage path.
func (c tgChannel) send(ctx context.Context, d delivery, text string) error {
	chatID := ""
	if c.b.TG != nil {
		chatID = c.b.TG.ChatID
	}
	return c.b.tg.send(ctx, chatID, text)
}

// retryDelay surfaces Telegram's retry_after so the outbox waits exactly as
// long as the API asked.
func (c tgChannel) retryDelay(err error) (time.Duration, bool) {
	if rl, ok := err.(*tgRateLimit); ok {
		return rl.After, true
	}
	return 0, false
}

// stream attaches the sendMessageDraft preview used by cloud workers; the
// draft is ephemeral and the queued sendMessage still persists the reply.
func (c tgChannel) stream(ctx context.Context) (context.Context, streamPreview) {
	if c.b.TG == nil {
		return ctx, nil
	}
	chatID, e := strconv.ParseInt(c.b.TG.ChatID, 10, 64)
	if e != nil || chatID == 0 {
		return ctx, nil
	}
	draft := newTGDraft(ctx, c.b.tg, chatID)
	return chat.WithDelta(ctx, draft.push), draft
}

func (c tgChannel) cloudQueue() (string, string) { return tgQueueName, tgLockKey }
