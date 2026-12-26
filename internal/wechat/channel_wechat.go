package wechat

import (
	"context"
	"time"
)

// wechatChannel is the iLink transport: getupdates polling, object messages
// with context_token replies, and cursor watermarks.
type wechatChannel struct{ b *bot }

func (c wechatChannel) name() string        { return "微信" }
func (c wechatChannel) traceSource() string { return "wechat" }

// pushReady: WeChat needs a stored context token from the last inbound
// message before proactive pushes can reach the owner.
func (c wechatChannel) pushReady() bool { return c.b.Token != "" }

func (c wechatChannel) serve(ctx context.Context) error { return c.b.serve(ctx) }

// acceptUpdate normalizes an iLink message into incoming. Non-message or
// non-owner updates are dropped inside acceptAt.
func (c wechatChannel) acceptUpdate(ctx context.Context, raw any) error {
	m, ok := raw.(message)
	if !ok {
		return nil
	}
	return c.b.acceptAt(ctx, m, time.Now())
}

// send delivers one outbox segment as an object message; d.Token carries the
// WeChat context_token so the reply lands in the right conversation.
func (c wechatChannel) send(ctx context.Context, d delivery, text string) error {
	msg := object{"from_user_id": "", "to_user_id": c.b.Account.Owner, "client_id": d.ID, "message_type": 2, "message_state": 2, "item_list": []object{{"type": 1, "text_item": object{"text": text}}}}
	if d.Token != "" {
		msg["context_token"] = d.Token
	}
	_, e := c.b.Account.call(ctx, "sendmessage", object{"msg": msg})
	return e
}

func (c wechatChannel) retryDelay(error) (time.Duration, bool) { return 0, false }

// WeChat has no streaming preview; replies arrive only through the outbox.
func (c wechatChannel) stream(ctx context.Context) (context.Context, streamPreview) {
	return ctx, nil
}

func (c wechatChannel) cloudQueue() (string, string) { return queueName, lockKey }
