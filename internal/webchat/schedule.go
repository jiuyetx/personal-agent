package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"personal-agent/internal/chat"
	"personal-agent/internal/schedule"
)

// Agent-facing scheduled tasks. The model supplies a run expression and a
// payload; the store seals the payload and the scheduler fires it later.
const (
	schedTextRunes = 2000
	schedListLimit = 20
)

var (
	scheduleCreateSchema = json.RawMessage(`{"type":"object","properties":{"kind":{"type":"string","enum":["reminder","prompt"],"description":"reminder sends the text verbatim; prompt runs it as a chat question and delivers the answer"},"when":{"type":"string","description":"in 30m | once YYYY-MM-DD HH:MM | every 2h | @hourly | @daily HH:MM | @weekdays HH:MM | @weekly mon,wed HH:MM | @monthly 1 HH:MM | five-field cron 'minute hour day month weekday'. All times are Asia/Shanghai."},"text":{"type":"string","description":"Reminder text, or the instruction/question to execute at fire time"}},"required":["kind","when","text"],"additionalProperties":false}`)
	scheduleMoveSchema   = json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Task id from schedule_list"},"when":{"type":"string","description":"New run expression, Asia/Shanghai. Same supported formats as schedule_create."}},"required":["id","when"],"additionalProperties":false}`)
	scheduleListSchema   = json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)
	scheduleUpdateSchema = json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Task id from schedule_list"},"action":{"type":"string","enum":["pause","resume","cancel"]}},"required":["id","action"],"additionalProperties":false}`)
)

type scheduleCreateArgs struct {
	Kind string `json:"kind"`
	When string `json:"when"`
	Text string `json:"text"`
}

type scheduleUpdateArgs struct {
	ID     string `json:"id"`
	Action string `json:"action"`
}

func formatSched(x schedRow) string {
	kind := "reminder"
	if x.Kind == schedule.Prompt {
		kind = "prompt"
	}
	next := "-"
	if x.Status == "active" || x.Status == "paused" {
		next = x.NextRunAt.In(schedule.China).Format("2006-01-02 15:04")
	}
	return fmt.Sprintf("%s [%s %s] schedule=%s, next %s 北京时间, ran %d times", x.ID, kind, x.Status, x.Spec, next, x.Runs)
}

// scheduleTools returns the create/list/update tools bound to one owner and
// the conversation that receives deliveries.
func (s *server) scheduleTools(owner int64, conversation string) []chat.Tool {
	st, ok := s.store.(interface {
		scheduledCreate(context.Context, int64, string, string, string, string, []byte, time.Time) (schedRow, error)
		scheduledList(context.Context, int64) ([]schedRow, error)
		scheduledUpdate(context.Context, int64, string, string) (schedRow, error)
		scheduledSeal(int64, string, schedPayload) ([]byte, error)
	})
	if !ok {
		return nil
	}
	tools := []chat.Tool{
		{
			Name:        "schedule_create",
			Description: "Create a scheduled task that fires at a future time: a reminder text, or a prompt executed as a chat turn whose answer is delivered back. Times are Asia/Shanghai; 'when' accepts in 30m, once YYYY-MM-DD HH:MM, every 2h, @daily HH:MM, @weekdays HH:MM, @weekly mon HH:MM, @monthly D HH:MM, or a five-field cron expression.",
			Parameters:  scheduleCreateSchema,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args scheduleCreateArgs
				if decodeStrict(raw, &args) != nil {
					return "", errInvalid
				}
				kind := strings.TrimSpace(args.Kind)
				if !schedule.ValidKind(kind) {
					return "", errInvalid
				}
				text := strings.TrimSpace(args.Text)
				if text == "" || utf8.RuneCountInString(text) > schedTextRunes {
					return "", errInvalid
				}
				sch, err := schedule.Parse(args.When, time.Now())
				if err != nil {
					return "", err
				}
				next, ok := sch.First(time.Now())
				if !ok {
					return "", errors.New("the expression has no future fire time")
				}
				// The id is needed for the payload binding before insert.
				id := randomID()
				sealed, err := st.scheduledSeal(owner, id, schedPayload{Text: text})
				if err != nil {
					return "", err
				}
				row, err := st.scheduledCreate(ctx, owner, id, kind, sch.String(), conversation, sealed, next)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("Scheduled %s. %s", formatSched(row), "It will fire in this conversation."), nil
			},
		},
		{
			Name:        "schedule_list",
			Description: "List the user's scheduled tasks with ids, kinds, expressions and next run times.",
			Parameters:  scheduleListSchema,
			ReadOnly:    true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				if decodeStrict(raw, &struct{}{}) != nil {
					return "", errInvalid
				}
				rows, err := st.scheduledList(ctx, owner)
				if err != nil {
					return "", err
				}
				if len(rows) == 0 {
					return "No scheduled tasks.", nil
				}
				var b strings.Builder
				b.WriteString(toolResultHint)
				b.WriteByte('\n')
				for i, x := range rows {
					if i >= schedListLimit {
						break
					}
					fmt.Fprintf(&b, "- %s", formatSched(x))
					if store, ok := s.store.(*store); ok {
						if _, raw, err := store.scheduledGet(ctx, owner, x.ID); err == nil {
							var p schedPayload
							if json.Unmarshal(raw, &p) == nil {
								fmt.Fprintf(&b, " — %q", clipRunes(p.Text, 180))
							}
						}
					}
					b.WriteByte('\n')
				}
				return strings.TrimSuffix(b.String(), "\n"), nil
			},
		},
		{
			Name:        "schedule_update",
			Description: "Pause, resume or cancel a scheduled task by id.",
			Parameters:  scheduleUpdateSchema,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args scheduleUpdateArgs
				if decodeStrict(raw, &args) != nil || !validID.MatchString(args.ID) {
					return "", errInvalid
				}
				row, err := st.scheduledUpdate(ctx, owner, args.ID, args.Action)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("Task %s is now %s.", row.ID, row.Status), nil
			},
		},
	}
	if db, ok := s.store.(*store); ok {
		tools = append(tools, chat.Tool{
			Name:        "schedule_reschedule",
			Description: "Change the run time or recurrence of an existing task explicitly selected by the user. Preserves its contents, delivery conversation and paused state.",
			Parameters:  scheduleMoveSchema,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args struct {
					ID   string `json:"id"`
					When string `json:"when"`
				}
				if decodeStrict(raw, &args) != nil || !validID.MatchString(args.ID) {
					return "", errInvalid
				}
				now := time.Now()
				spec, err := schedule.Parse(args.When, now)
				if err != nil {
					return "", errInvalid
				}
				next, ok := spec.First(now)
				if !ok {
					return "", errInvalid
				}
				row, err := db.scheduledReschedule(ctx, owner, args.ID, spec.String(), next)
				if err != nil {
					return "", err
				}
				return formatSched(row), nil
			},
		})
	}
	return tools
}

// The scheduler runs inside the webchat process. It leases due tasks through
// claim_scheduled, then executes each inside its owner's scope: reminders are
// appended as a turn, prompts go through the normal chat pipeline and commit
// their own turn. Deliveries land in the conversation that created the task.
func (s *server) startScheduler() func() {
	st, ok := s.store.(*store)
	if !ok {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		tick := time.NewTicker(20 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				s.scheduleTick(ctx, st)
			}
		}
	}()
	return cancel
}

func (s *server) scheduleTick(ctx context.Context, st *store) {
	claims, err := st.claimScheduled(ctx, 4)
	if err != nil {
		return
	}
	for _, c := range claims {
		s.fireScheduled(ctx, st, c.Owner, c.ID)
	}
}

func (s *server) fireScheduled(ctx context.Context, st *store, owner int64, id string) {
	row, plain, err := st.scheduledGet(ctx, owner, id)
	if err != nil || row.Status != "active" {
		return
	}
	var payload schedPayload
	if json.Unmarshal(plain, &payload) != nil || strings.TrimSpace(payload.Text) == "" {
		_ = st.scheduledAdvance(ctx, owner, id, row.NextRunAt, row.NextRunAt, "failed")
		return
	}
	sch, err := schedule.ParseStored(row.Spec)
	now := time.Now()
	fireAt := row.NextRunAt
	var next time.Time
	terminal := ""
	if err != nil {
		terminal = "failed"
	} else if n, ok := sch.Next(fireAt, now); ok {
		next = n
	} else {
		terminal = "done"
	}
	if next.IsZero() {
		next = fireAt
	}
	if terminal == "failed" {
		_ = st.scheduledAdvance(ctx, owner, id, fireAt, next, terminal)
		return
	}
	if row.Kind == schedule.Prompt {
		// A prompt occupies the owner's single chat slot; when it is busy the
		// claim simply expires and the task retries on a later tick.
		if err := s.admit(owner); err != nil {
			return
		}
		pctx, cancel := context.WithTimeout(ctx, 150*time.Second)
		runErr := s.runScheduledPrompt(pctx, st, owner, row, payload.Text, next, terminal)
		cancel()
		s.release(owner)
		if runErr != nil && !errors.Is(runErr, errConflict) {
			if !sch.Once.IsZero() {
				terminal = "failed"
			}
			_ = st.scheduledAdvance(ctx, owner, id, fireAt, next, terminal)
		}
		return
	}
	if row.Kind == schedule.Reminder {
		rev, terr := s.scheduledRevision(ctx, owner, row.Conv)
		if terr != nil {
			_ = st.scheduledAdvance(ctx, owner, id, fireAt, next, "failed")
			return
		}
		marker := "定时提醒 " + row.Spec
		if terminal == "done" {
			marker += "（最后一次）"
		}
		if err := st.scheduledDeliver(ctx, owner, id, row.Conv, turn{Revision: rev, Question: marker, Answer: payload.Text}, fireAt, next, terminal); err != nil {
			// A lost revision race or transient store error leaves the claim
			// to expire; the task retries on a later tick instead of failing.
			return
		}
		return
	}
	// Unknown kind: fail the task without firing.
	_ = st.scheduledAdvance(ctx, owner, id, fireAt, next, "failed")
}

// scheduledRevision returns the next turn revision for a conversation,
// creating it implicitly at revision 1 when missing or deleted.
func (s *server) scheduledRevision(ctx context.Context, owner int64, conv string) (int64, error) {
	history, err := s.store.history(ctx, owner, conv, 0)
	if err != nil {
		if errors.Is(err, errMissing) {
			return 1, nil
		}
		return 0, err
	}
	return snapshotOf(history).Revision + 1, nil
}

// runScheduledPrompt executes the prompt through the shared chat pipeline in
// the task's conversation and commits the resulting turn itself.
func (s *server) runScheduledPrompt(ctx context.Context, st *store, owner int64, task schedRow, prompt string, next time.Time, terminal string) error {
	conv := task.Conv
	scope := scheduledExecution{taskID: task.ID, goalID: conv}
	ctx = context.WithValue(ctx, scheduledExecutionKey{}, scope)
	t := &trace{ID: randomID(), Start: time.Now()}
	if err := s.journal.record(t); err != nil {
		return err
	}
	defer func() {
		t.Duration = time.Since(t.Start).Microseconds()
		t.Status = 200
		if err := s.journal.record(t); err != nil {
			_ = json.NewEncoder(os.Stderr).Encode(t)
		}
	}()
	var snap chat.Snapshot
	history, err := s.store.history(ctx, owner, conv, 0)
	switch {
	case err == nil:
		snap = snapshotOf(history)
	case errors.Is(err, errMissing):
		snap = chat.Snapshot{}
	default:
		return err
	}
	service := s.chatService(t, owner, conv, &snap, prompt, nil, nil, false)
	service.Store = scheduledConversation{
		convStore: convStore{s.store, owner, conv}, store: st, task: task, next: next, terminal: terminal,
	}
	_, _, err = service.Reply(ctx, prompt, nil)
	return err
}

func (s *server) release(owner int64) {
	s.mu.Lock()
	delete(s.active, owner)
	s.mu.Unlock()
}
