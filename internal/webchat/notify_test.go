package webchat

import (
	"context"
	"testing"
	"time"

	"personal-agent/internal/notify"
)

type fakeNotifier struct{ ch chan notify.Notice }

func (f *fakeNotifier) Push(_ context.Context, n notify.Notice) error {
	f.ch <- n
	return nil
}

func TestConversationURL(t *testing.T) {
	id := "0123456789abcdef0123456789abcdef"
	if got := conversationURL(id); got != "personalagent://conversation/"+id {
		t.Fatalf("conversationURL = %q", got)
	}
}

func TestPush(t *testing.T) {
	s := testServer(t, &fakeStore{}, "")
	fn := &fakeNotifier{ch: make(chan notify.Notice, 2)}
	s.notifier = fn

	// No conversation link when convID is empty.
	s.push(notify.Active, "evt-1", "", "标题", "摘要")
	select {
	case n := <-fn.ch:
		if n.ID != "evt-1" || n.Level != notify.Active || n.Title != "标题" || n.Body != "摘要" || n.URL != "" {
			t.Fatalf("unexpected notice: %+v", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("notice not forwarded")
	}

	// convID produces the app deep link.
	id := "0123456789abcdef0123456789abcdef"
	s.push(notify.TimeSensitive, "evt-2", id, "标题", "摘要")
	select {
	case n := <-fn.ch:
		if n.URL != "personalagent://conversation/"+id {
			t.Fatalf("unexpected url: %q", n.URL)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("notice not forwarded")
	}

	// Nil notifier is a no-op.
	s.notifier = nil
	s.push(notify.Active, "evt-3", id, "标题", "摘要")
}

func TestApprovalNoticeBindsRecipientAndOmitsActionContent(t *testing.T) {
	s := &server{barkOwner: 1002}
	fn := &fakeNotifier{ch: make(chan notify.Notice, 2)}
	s.notifier = fn
	s.notifyApproval(1001, randomID())
	id := randomID()
	s.notifyApproval(1002, id)
	select {
	case n := <-fn.ch:
		if n.URL != "personalagent://action/"+id || n.Body != "有一项操作需要你确认。" {
			t.Fatalf("unexpected approval notice: %+v", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing account-scoped notice")
	}
}
