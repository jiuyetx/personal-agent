package webchat

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/api/googleapi"
)

type mailWatch struct {
	owner   int64
	account string
}

// Keep idle watches out of the interactive connector's per-owner slot.
func (g *googlePlugin) reserveConnector(owner int64, op, account string) (func(), bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if op == "alerts" {
		key := mailWatch{owner, account}
		if g.watches[key] || len(g.watches) >= 64 {
			return nil, false
		}
		g.watches[key] = true
		return func() { g.mu.Lock(); delete(g.watches, key); g.mu.Unlock() }, true
	}
	if g.active[owner] || len(g.active) >= 32 {
		return nil, false
	}
	g.active[owner] = true
	return func() { g.mu.Lock(); delete(g.active, owner); g.mu.Unlock() }, true
}

// No mail content or credentials are needed in the notification payload.
type mailAlerts struct {
	Cursor string   `json:"cursor"`
	IDs    []string `json:"ids"`
	Reset  bool     `json:"reset"`
	epoch  string
}

func (s *server) watchMail(ctx context.Context, r *http.Request, owner int64, in connectorRequest) (any, error) {
	if in.Action != "" && in.Action != "watch" {
		return nil, errInvalid
	}
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(15 * time.Second):
			}
			if current, err := s.authorize(r); err != nil {
				return nil, err
			} else if current != owner {
				return nil, errUnauthenticated
			}
		}
		// Reload the grant on each pass so disconnection stops an open watch.
		out, err := s.connectorOperation(ctx, owner, sessionTag(r), "alerts", in)
		if err != nil {
			return nil, err
		}
		batch := out.(mailAlerts)
		if in.Action != "watch" || attempt == 3 || batch.Cursor != in.Cursor || batch.Reset || len(batch.IDs) != 0 {
			s.queueProactiveMail(owner, in.Account, batch)
			return batch, nil
		}
	}
}

func (b mailbox) baseline(ctx context.Context, reset bool) (mailAlerts, error) {
	p, err := b.api.Users.GetProfile("me").Context(ctx).Do()
	if err != nil {
		return mailAlerts{}, err
	}
	if p.HistoryId == 0 || !strings.EqualFold(p.EmailAddress, b.rec.Account.Email) {
		return mailAlerts{}, errGoogleLogin
	}
	return mailAlerts{Cursor: strconv.FormatUint(p.HistoryId, 10), IDs: []string{}, Reset: reset}, nil
}

func (b mailbox) alerts(ctx context.Context, cursor string) (mailAlerts, error) {
	if cursor == "" {
		return b.baseline(ctx, false)
	}
	start, err := strconv.ParseUint(cursor, 10, 64)
	if err != nil || start == 0 {
		return mailAlerts{}, errInvalid
	}
	h, err := b.api.Users.History.List("me").StartHistoryId(start).HistoryTypes("messageAdded").MaxResults(15).Context(ctx).Do()
	var api *googleapi.Error
	if errors.As(err, &api) && api.Code == 404 {
		return b.baseline(ctx, true)
	}
	if err != nil {
		return mailAlerts{}, err
	}
	if h.HistoryId < start {
		return mailAlerts{}, errModel
	}
	batch := mailAlerts{IDs: []string{}}
	if b.rec.Account.Mode == "manage" {
		batch.epoch = b.rec.Epoch
	}
	seen := map[string]bool{}
	last := start
	for _, row := range h.History {
		if row == nil || row.Id <= last || row.Id > h.HistoryId {
			return mailAlerts{}, errModel
		}
		last = row.Id
		for _, added := range row.MessagesAdded {
			if added == nil || added.Message == nil {
				return mailAlerts{}, errModel
			}
			id := added.Message.Id
			if seen[id] {
				continue
			}
			seen[id] = true
			m, err := b.get(ctx, id, false)
			if errors.As(err, &api) && api.Code == 404 {
				continue
			}
			if err != nil {
				return mailAlerts{}, err
			}
			if m.Inbox && m.Unread && m.Priority == "高" {
				batch.IDs = append(batch.IDs, id)
			}
		}
	}
	// Only acknowledge records actually processed. The next request resumes
	// after the last record when Gmail has more pages.
	if h.NextPageToken == "" {
		last = h.HistoryId
	} else if last == start {
		return mailAlerts{}, errModel
	}
	batch.Cursor = strconv.FormatUint(last, 10)
	return batch, nil
}

func (s *server) queueProactiveMail(owner int64, accountID string, batch mailAlerts) {
	st, ok := s.store.(*store)
	if !ok || s.googleApps == nil || batch.epoch == "" || len(batch.IDs) == 0 ||
		!slices.Contains(proactiveOwners(), owner) {
		return
	}
	s.startBG(func(ctx context.Context) {
		enqueueCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		queued := false
		for _, id := range batch.IDs {
			created, err := st.enqueueProactive(enqueueCtx, owner, accountID, batch.epoch,
				proactivePriorityMail, id, proactivePayload{MailID: id})
			if err != nil {
				break
			}
			queued = queued || created
		}
		if queued {
			s.runProactive(ctx)
		}
	})
}
