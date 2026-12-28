package webchat

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"personal-agent/internal/bark"
	"personal-agent/internal/notify"
)

// Push delivery is owned by this process: the iOS app never holds the Bark
// device credential, so every proactive notice originates here and carries a
// personalagent:// deep link that opens the referenced conversation. The
// capability is wired now; event call sites are added as they are needed.

// pushScheme is the iOS app's conversation route, registered in Info.plist.
const pushScheme = "personalagent"

// conversationURL builds the deep link the Bark notice opens on tap.
func conversationURL(id string) string {
	return pushScheme + "://conversation/" + id
}

// notifier builds the Bark-backed push channel from Config. It returns nil
// when no device key is configured, which disables proactive pushes without
// affecting chat.
func (c Config) notifier() (notify.Notifier, error) {
	if strings.TrimSpace(c.BarkDeviceKey) == "" {
		return nil, nil
	}
	return bark.New(bark.Config{
		Server:    c.BarkServer,
		DeviceKey: c.BarkDeviceKey,
		Group:     c.BarkGroup,
		Page:      c.BarkURL,
	})
}

// push queues one proactive notice for the phone user without blocking the
// caller. eventID deduplicates retried state transitions downstream; convID,
// when set, deep-links the notice into that conversation. Title and body must
// already be short, sanitized summaries — never prompts, tokens, paths or
// secrets. Delivery is best-effort: failures are logged and dropped.
func (s *server) push(level notify.Level, eventID, convID, title, body string) {
	n := s.notifier
	if n == nil {
		return
	}
	notice := notify.Notice{ID: eventID, Level: level, Title: title, Body: body}
	if convID != "" {
		notice.URL = conversationURL(convID)
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := n.Push(ctx, notice); err != nil {
			// Provider errors never contain the device key.
			fmt.Fprintln(os.Stderr, "Bark 推送失败（已放弃）:", err)
		}
	}()
}
