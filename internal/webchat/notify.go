package webchat

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"personal-agent/internal/bark"
	"personal-agent/internal/notify"
)

// Push delivery is owned by this process: the iOS app never holds the Bark
// device credential, so every proactive notice originates here and carries a
// personalagent:// deep link that opens the referenced conversation.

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
	notice := notify.Notice{ID: eventID, Level: level, Title: title, Body: body}
	if convID != "" {
		notice.URL = conversationURL(convID)
	}
	s.deliverNotice(notice)
}

func (s *server) notifyApproval(owner int64, id string) {
	if owner <= 0 || s.barkOwner != owner || !validID.MatchString(id) {
		return
	}
	s.deliverNotice(notify.Notice{
		ID: "approval-" + id, Level: notify.Active, Title: "Personal Agent",
		Body: "有一项操作需要你确认。", URL: pushScheme + "://action/" + id,
	})
}

func (s *server) deliverNotice(notice notify.Notice) {
	n := s.notifier
	if n == nil {
		return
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

func (c Config) barkRecipient() (int64, error) {
	if c.BarkOwner == "" {
		return 0, nil
	}
	owner, err := strconv.ParseInt(c.BarkOwner, 10, 64)
	if err != nil || owner <= 0 || owner >= 1<<53 {
		return 0, fmt.Errorf("invalid WEBCHAT_BARK_OWNER_ID")
	}
	return owner, nil
}

// barkTick is only enabled for a configured recipient on servers without
// APNs. Claim in a short transaction, then send after commit. A crashed
// worker leaves a lease that another process can recover.
func (s *server) barkTick(ctx context.Context, st *store) {
	owner := s.barkOwner
	if owner <= 0 || s.notifier == nil || s.apns != nil || st.barkOwner != owner {
		return
	}
	prefs, err := st.followupSettings(ctx, owner)
	now := time.Now()
	if err != nil || quietUntil(now, prefs.QuietStart, prefs.QuietEnd).After(now) {
		return
	}
	var id string
	var sealed []byte
	var attempt int
	err = st.scoped(ctx, owner, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `UPDATE webchat.agent_events SET bark_attempts=bark_attempts+1,
			bark_due=now()+interval '2 minutes' WHERE owner_id=$1 AND id=(
				SELECT id FROM webchat.agent_events WHERE owner_id=$1 AND bark_due<=now()
				AND created_at>now()-interval '24 hours' AND bark_attempts<5
				ORDER BY bark_due,id LIMIT 1 FOR UPDATE SKIP LOCKED)
			RETURNING id,payload,bark_attempts`, owner).Scan(&id, &sealed, &attempt)
	})
	if err != nil {
		return
	}
	data, err := st.agentEventOpen(owner, id, sealed)
	if err != nil {
		return
	}
	target := id
	if data.TargetKind == "turn" {
		target = data.Target
	}
	if !validID.MatchString(target) {
		return
	}
	link := conversationURL(target)
	if data.TargetKind == "turn" && data.Revision > 0 {
		link += "?revision=" + strconv.FormatInt(data.Revision, 10)
	}
	send, cancel := context.WithTimeout(ctx, 15*time.Second)
	notice := notify.Notice{ID: "work-" + id, Level: notify.Active, Title: "Personal Agent", Body: pushBody(data.Outcome), URL: link}
	if data.Outcome == "interest_brief" {
		attempted := false
		guardErr := s.withInterestNotice(send, st, owner, data, func(guard context.Context) {
			attempted = true
			err = s.notifier.Push(guard, notice)
		}, interestNoticeClaim{event: id, attempt: attempt, bark: true})
		if errors.Is(guardErr, errDenied) || errors.Is(guardErr, pgx.ErrNoRows) {
			err = nil
		} else if guardErr != nil && !(attempted && err == nil) {
			err = guardErr
		}
	} else {
		err = s.notifier.Push(send, notice)
	}
	cancel()
	if err != nil && attempt < 5 {
		return
	}
	finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer stop()
	_ = st.scoped(finish, owner, func(tx pgx.Tx) error {
		_, err := tx.Exec(finish, `UPDATE webchat.agent_events SET bark_due=NULL
			WHERE owner_id=$1 AND id=$2 AND bark_attempts=$3`, owner, id, attempt)
		return err
	})
}
