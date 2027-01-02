package webchat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/api/gmail/v1"
	"google.golang.org/api/option"

	"personal-agent/internal/workflow"
)

type proactiveMailCursor struct {
	epoch  string
	cursor string
}

func (s *server) wakeProactive() {
	select {
	case s.proactiveWake <- struct{}{}:
	default:
	}
}

func (s *server) runProactiveDelivery(ctx context.Context, st *store) {
	// The source scan catches changes while clients are away. The lighter
	// ticker drains queued drafts and publishes durable timeline updates.
	scan := time.NewTicker(5 * time.Minute)
	deliver := time.NewTicker(30 * time.Second)
	defer scan.Stop()
	defer deliver.Stop()
	cursors := make(map[mailWatch]proactiveMailCursor)
	scanOffset := 0
	s.wakeProactive()
	for {
		select {
		case <-ctx.Done():
			return
		case <-scan.C:
			owners := proactiveOwners()
			for key := range cursors {
				if !slices.Contains(owners, key.owner) {
					delete(cursors, key)
				}
			}
			if len(owners) == 0 {
				continue
			}
			// Rotate the first owner so a busy source cannot consume every scan.
			scanOffset %= len(owners)
			owners = append(slices.Clone(owners[scanOffset:]), owners[:scanOffset]...)
			scanOffset++
			s.withProactiveSlot(ctx, func(ctx context.Context) {
				s.scanProactiveSources(ctx, st, owners, cursors)
			})
			s.wakeProactive()
		case <-deliver.C:
			s.wakeProactive()
		case <-s.proactiveWake:
			s.runProactive(ctx)
			publish, cancel := context.WithTimeout(ctx, 5*time.Second)
			for _, owner := range proactiveOwners() {
				_ = st.publishProactiveDrafts(publish, owner)
			}
			cancel()
		}
	}
}

func (s *server) scanProactiveSources(ctx context.Context, st *store, owners []int64, cursors map[mailWatch]proactiveMailCursor) {
	for _, owner := range owners {
		if ctx.Err() != nil {
			return
		}
		grants, err := st.connectionList(ctx, owner, "")
		if err != nil {
			continue
		}
		// Drop cursors for removed connections. A replaced grant starts with
		// its own cursor even when the account ID remains the same.
		current := make(map[string]bool, len(grants))
		for _, grant := range grants {
			if grant.Account.Kind == "gmail" && grant.Account.Mode == "manage" {
				current[grant.Account.ID] = true
			}
		}
		for key := range cursors {
			if key.owner == owner && !current[key.account] {
				delete(cursors, key)
			}
		}
		for _, grant := range grants {
			if ctx.Err() != nil {
				return
			}
			if grant.Account.Mode != "manage" {
				continue
			}
			sourceCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			switch grant.Account.Kind {
			case "gmail":
				key := mailWatch{owner: owner, account: grant.Account.ID}
				if next, err := s.scanProactiveMail(sourceCtx, st, owner, grant, cursors[key]); err == nil {
					cursors[key] = next
				}
			case "calendar":
				_ = s.enqueueCalendarConflicts(sourceCtx, owner, grant)
			}
			cancel()
		}
	}
}

func (s *server) scanProactiveMail(ctx context.Context, st *store, owner int64, grant grantRecord, cursor proactiveMailCursor) (proactiveMailCursor, error) {
	grant, err := s.googleApps.refresh(ctx, owner, grant)
	if err != nil {
		return cursor, err
	}
	api, err := gmail.NewService(ctx, option.WithHTTPClient(s.googleApps.authorized(grant.Token)))
	if err != nil {
		return cursor, err
	}
	rules, err := st.mailRules(ctx, owner)
	if err != nil {
		return cursor, err
	}
	box := mailbox{api: api, rec: grant, owner: owner, rules: rules}
	if cursor.epoch != grant.Epoch {
		cursor = proactiveMailCursor{epoch: grant.Epoch}
	}
	batch, err := box.alerts(ctx, cursor.cursor)
	if err != nil {
		return cursor, err
	}
	if cursor.cursor == "" || batch.Reset {
		page, err := box.list(ctx, connectorRequest{Query: "in:inbox is:unread newer_than:2d"})
		if err != nil {
			return cursor, err
		}
		for _, row := range page.Items {
			if row.Inbox && row.Unread && row.Priority == "高" {
				batch.IDs = append(batch.IDs, row.ID)
			}
		}
	}
	for _, id := range batch.IDs {
		if _, err := st.enqueueProactive(ctx, owner, grant.Account.ID, grant.Epoch,
			proactivePriorityMail, id, proactivePayload{MailID: id}); err != nil {
			return cursor, err
		}
	}
	cursor.cursor = batch.Cursor
	return cursor, nil
}

func (s *store) publishProactiveDrafts(ctx context.Context, owner int64) error {
	return s.scoped(ctx, owner, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id,source FROM webchat.actions
			WHERE owner_id=$1 AND status='pending' AND tainted AND source LIKE $2
			ORDER BY created_at,id LIMIT $3 FOR SHARE`, owner, proactiveActionPrefix+"%", actionPendingLimit)
		if err != nil {
			return err
		}
		type draft struct{ id, source string }
		drafts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (draft, error) {
			var item draft
			err := row.Scan(&item.id, &item.source)
			return item, err
		})
		if err != nil {
			return err
		}
		seen := make(map[string]bool)
		for _, item := range drafts {
			if !validID.MatchString(strings.TrimPrefix(item.source, proactiveActionPrefix)) || seen[item.source] {
				continue
			}
			seen[item.source] = true
			event := agentEvent{Outcome: "pending", Title: "有待审草案", Detail: "请核对内容后再决定是否批准。",
				Target: item.id, TargetKind: "action"}
			if err := s.recordAgentEvent(ctx, tx, owner, eventID("proactive_draft", item.source), true, true, event); err != nil {
				return err
			}
		}
		return nil
	})
}

// A receipt has its own stable timeline ID. The work card stays at creation
// time, while each finished attempt can be opened from its notification.
func (s *store) workReceipt(ctx context.Context, tx pgx.Tx, owner int64, key string, event agentEvent) error {
	return s.recordAgentEvent(ctx, tx, owner, eventID(event.TargetKind, key), true, true, event)
}

func (v workflowState) workTitle() string {
	if name := v.title(); name != "" {
		return name
	}
	return workflowLabel(v.Input.Kind)
}

// Choose the final deliverable, never a plan or a partial failed step.
func (v workflowState) workText(limit int) string {
	if v.Run.Status != workflow.Completed {
		return ""
	}
	for _, key := range []string{"deliver", "summary", "report"} {
		var out strings.Builder
		for _, a := range v.Artifacts[key] {
			if key == "report" {
				fmt.Fprintf(&out, "%s\n", a.Title)
			}
			out.WriteString(a.Text)
			out.WriteString("\n\n")
			if out.Len() > limit*4 {
				break
			}
		}
		if text := strings.TrimSpace(out.String()); text != "" {
			return clipRunes(text, limit)
		}
	}
	return ""
}

func (v workflowState) receipt() agentEvent {
	e := agentEvent{Target: v.Input.ID, TargetKind: "workflow", Outcome: string(v.Run.Status)}
	switch v.Run.Status {
	case workflow.Completed:
		e.Title = "已完成 · " + v.workTitle()
		e.Detail = v.workText(1500)
		if e.Detail == "" {
			e.Detail = "可以打开任务详情查看完整记录。"
		} else {
			e.Options = []followupOption{
				{Label: "列出下一步", Work: "根据这份成果，列出三项具体可执行的下一步，不执行外部操作"},
				{Label: "提炼重点", Work: "用三句话概括这份成果，标出还需要确认的事实"},
			}
		}
	case workflow.Expired:
		e.Title, e.Detail = "已过期 · "+v.workTitle(), "任务超过了执行期限。可以在对话中重新安排。"
	case workflow.Failed:
		e.Title = "未能完成 · " + v.workTitle()
		e.Detail = "可以打开任务详情查看原因，再决定是否重试。"
		if v.Connection != nil {
			e.Detail = "需要重新连接账号，请打开任务详情查看。"
		} else if n := v.Run.FailedAt; n > 0 && n <= len(v.Run.Steps) {
			switch v.Run.Steps[n-1].Code {
			case workflow.NoData:
				e.Detail = "没有找到需要的资料。请检查资料或调整范围后重试。"
			case workflow.Timeout, workflow.Unavailable:
				e.Detail = "服务暂时无法响应，已停止自动重试。可以从任务详情重试。"
			}
		}
	}
	return e
}

func actionOutcome(id, summary, state string) agentEvent {
	e := agentEvent{Target: id, TargetKind: "action", Detail: summary, Outcome: state}
	switch state {
	case "executed":
		e.Title = "已完成确认的操作"
	case "uncertain":
		e.Title = "操作结果待核实"
		e.Detail += "\n请先在原应用核对，避免重复执行。"
	case "failed":
		e.Title = "操作未成功"
	}
	return e
}

func taskOutcome(x task) agentEvent {
	title := "对话导出"
	if x.Tool == checklistTool {
		title = "行动清单"
	}
	// The original task owns the revocable export. Don't copy its text
	// into a permanent message that would survive explicit erasure.
	e := agentEvent{Target: x.ID, TargetKind: "task", Outcome: x.Status}
	if x.Status == "completed" {
		e.Title, e.Detail = title+"已完成", "可以在网页版「任务与授权」中查看结果。"
	} else {
		e.Title, e.Detail = title+"未成功", "可以在网页版「任务与授权」中查看执行记录。"
	}
	return e
}

// Web chat has separate threads. Fetch a small account-wide list without
// scanning unrelated conversations. Automatic turns keep their single copy
// in turns, so deleting a conversation also removes its text here.
func (s *store) recentWork(ctx context.Context, owner int64) ([]timelineItem, error) {
	items := []timelineItem{}
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id,(extract(epoch from created_at)*1000000)::bigint,payload
			FROM webchat.agent_events WHERE owner_id=$1 AND delivery ORDER BY created_at DESC,id DESC LIMIT 5`, owner)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item := timelineItem{Kind: "followup"}
			var payload []byte
			if err := rows.Scan(&item.Target, &item.At, &payload); err != nil {
				return err
			}
			event, err := s.agentEventOpen(owner, item.Target, payload)
			if err != nil {
				return err
			}
			item.Followup = &event
			items = append(items, item)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		out := items[:0]
		for _, item := range items {
			f := item.Followup
			if f.TargetKind == "turn" {
				var sealed []byte
				err := tx.QueryRow(ctx, "SELECT payload FROM webchat.turns WHERE owner_id=$1 AND conversation_id=$2 AND revision=$3", owner, f.Target, f.Revision).Scan(&sealed)
				if errors.Is(err, pgx.ErrNoRows) {
					continue
				}
				if err != nil {
					return err
				}
				var value turn
				if err := s.openJSON(binding(owner, f.Target, f.Revision), sealed, &value); err != nil {
					return err
				}
				f.Title, f.Detail = value.Question, clipRunes(value.Answer, 1500)
			}
			f.Options = nil
			out = append(out, item)
		}
		items = out
		return nil
	})
	return items, err
}
