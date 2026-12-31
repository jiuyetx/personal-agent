package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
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

// Both the tool and the REST endpoint validate the same inputs. Only the
// REST caller may supply a conversation ID, outside the model's schema.
func (a scheduleCreateArgs) create(ctx context.Context, st *store, owner int64, conv string) (schedRow, error) {
	kind, text := strings.TrimSpace(a.Kind), strings.TrimSpace(a.Text)
	if !schedule.ValidKind(kind) || text == "" || utf8.RuneCountInString(text) > schedTextRunes {
		return schedRow{}, errInvalid
	}
	now := time.Now()
	sch, err := schedule.Parse(a.When, now)
	if err != nil {
		return schedRow{}, fmt.Errorf("%w: %v", errInvalid, err)
	}
	next, ok := sch.First(now)
	if !ok {
		return schedRow{}, fmt.Errorf("%w: the expression has no future fire time", errInvalid)
	}
	return st.scheduledCreate(ctx, owner, kind, sch.String(), conv, text, next)
}

type scheduleUpdateArgs struct {
	ID     string `json:"id"`
	Action string `json:"action"`
}

func formatSched(x schedRow) string {
	next := "-"
	if x.Status == "active" || x.Status == "paused" {
		next = x.NextRunAt.In(schedule.China).Format("2006-01-02 15:04")
	}
	return fmt.Sprintf("%s [%s %s] schedule=%s, next %s 北京时间, ran %d times", x.ID, x.Kind, x.Status, x.Spec, next, x.Runs)
}

// scheduleTools returns the create/list/update tools bound to one owner and
// the conversation that receives deliveries.
func (s *server) scheduleTools(owner int64, conversation string) []chat.Tool {
	st, ok := s.store.(*store)
	if !ok {
		return nil
	}
	return []chat.Tool{
		{
			Name:        "schedule_create",
			Description: "Create a server-side scheduled task that runs automatically even when the app is closed and posts the result back in chat (with push notifications when configured): a reminder text, or a prompt executed as a chat turn. Never tell the user you lack scheduling or notification permissions. Times are Asia/Shanghai; 'when' accepts in 30m, once YYYY-MM-DD HH:MM, every 2h, @daily HH:MM, @weekdays HH:MM, @weekly mon HH:MM, @monthly D HH:MM, or a five-field cron expression.",
			Parameters:  scheduleCreateSchema,
			Run: toolArgs(func(ctx context.Context, args scheduleCreateArgs) (string, error) {
				row, err := args.create(ctx, st, owner, conversation)
				if err != nil {
					return "", err
				}
				if w, ok := ctx.Value(timelineWriteKey{}).(*timelineWrite); ok {
					w.schedules = append(w.schedules, scheduledItem{schedRow: row, Text: args.Text})
					w.taskCreated = true
				}
				return fmt.Sprintf("Scheduled %s. %s", formatSched(row), "The server runs this automatically even if the app is closed, and posts the result in chat. No user message is needed."), nil
			}),
		},
		{
			Name:        "schedule_list",
			Description: "List the user's authoritative server-side scheduled tasks (reminder, prompt, gmail_brief, interest_brief) with ids, kinds, expressions and next run times. Call this before claiming whether automatic scheduling or proactive delivery is enabled.",
			Parameters:  scheduleListSchema,
			ReadOnly:    true,
			Run: toolArgs(func(ctx context.Context, _ struct{}) (string, error) {
				rows, err := st.scheduledList(ctx, owner, schedListLimit)
				if err != nil {
					return "", err
				}
				if len(rows) == 0 {
					return "No scheduled tasks.", nil
				}
				var b strings.Builder
				b.WriteString(toolResultHint)
				b.WriteByte('\n')
				for _, x := range rows {
					fmt.Fprintf(&b, "- %s", formatSched(x.schedRow))
					if x.Text != "" {
						fmt.Fprintf(&b, " — %q", clipRunes(x.Text, 180))
					}
					b.WriteByte('\n')
				}
				return strings.TrimSuffix(b.String(), "\n"), nil
			}),
		},
		{
			Name:        "schedule_update",
			Description: "Pause, resume or cancel a scheduled task by id.",
			Parameters:  scheduleUpdateSchema,
			Run: toolArgs(func(ctx context.Context, args scheduleUpdateArgs) (string, error) {
				if !validID.MatchString(args.ID) {
					return "", errInvalid
				}
				row, err := st.scheduledUpdate(ctx, owner, args.ID, args.Action)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("Task %s is now %s.", row.ID, row.Status), nil
			}),
		},
		{
			Name:        "schedule_reschedule",
			Description: "Change the run time or recurrence of an existing task explicitly selected by the user. Preserves its contents, delivery conversation and paused state.",
			Parameters:  scheduleMoveSchema,
			Run: toolArgs(func(ctx context.Context, args struct {
				ID   string `json:"id"`
				When string `json:"when"`
			}) (string, error) {
				if !validID.MatchString(args.ID) {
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
				row, err := st.scheduledReschedule(ctx, owner, args.ID, spec.String(), next)
				if err != nil {
					return "", err
				}
				return formatSched(row), nil
			}),
		},
	}
}

// The scheduler runs inside the webchat process. It leases due tasks through
// claim_scheduled, then executes each inside its owner's scope: reminders are
// appended as a turn, prompts go through the normal chat pipeline and commit
// their own turn. Deliveries land in the conversation that created the task.
func (s *server) scheduleTick(ctx context.Context, st *store) {
	claims, err := st.claimScheduled(ctx, 4)
	if err != nil {
		return
	}
	for _, c := range claims {
		s.fireScheduled(ctx, st, c.Owner, c.ID)
	}
}

func (s *server) interestScheduleTick(ctx context.Context, st *store) {
	claims, err := st.claimInterestScheduled(ctx, 4)
	if err != nil {
		return
	}
	for _, c := range claims {
		s.fireScheduled(ctx, st, c.Owner, c.ID)
	}
}

func (s *server) fireScheduled(ctx context.Context, st *store, owner int64, id string) {
	row, plain, err := st.scheduledGet(ctx, owner, id)
	if err != nil {
		if row.Kind == interestBriefKind && row.Status == "active" {
			_ = st.interestInvalid(ctx, owner, row)
		}
		return
	}
	if row.Status != "active" || row.NextRunAt.After(time.Now()) {
		return
	}
	var payload schedPayload
	if json.Unmarshal(plain, &payload) != nil || strings.TrimSpace(payload.Text) == "" {
		if row.Kind == interestBriefKind {
			_ = st.interestInvalid(ctx, owner, row)
		} else {
			_ = st.scheduledAdvance(ctx, owner, id, row.NextRunAt, row.NextRunAt, "failed")
		}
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
		if row.Kind == interestBriefKind {
			_ = st.interestInvalid(ctx, owner, row)
		} else {
			_ = st.scheduledAdvance(ctx, owner, id, fireAt, next, terminal)
		}
		return
	}
	if row.Kind == interestBriefKind {
		if !next.After(now) && terminal == "" {
			next, _ = sch.First(now)
		}
		s.fireInterestBrief(ctx, st, owner, row, payload, next)
		return
	}
	if row.Kind == gmailBriefKind {
		// One report per wake-up, including any changes accumulated during downtime.
		if !next.After(now) && terminal == "" {
			next, _ = sch.First(now)
		}
		s.fireGmailBrief(ctx, st, owner, row, payload, next, terminal)
		return
	}
	if row.Kind == schedule.Prompt {
		// A prompt occupies the owner's single chat slot. Local admission
		// rejection defers execution without writing a trace (the claim expires
		// and retries on a later tick). Once admitted, an upstream 429/busy
		// inside runScheduledPrompt records a 429 trace with error_kind="busy".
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
func (s *server) runScheduledPrompt(ctx context.Context, st *store, owner int64, task schedRow, prompt string, next time.Time, terminal string) (retErr error) {
	conv := task.Conv
	scope := scheduledExecution{taskID: task.ID, goalID: conv}
	ctx = context.WithValue(ctx, scheduledExecutionKey{}, scope)
	t := &trace{
		ID:     randomID(),
		Start:  time.Now(),
		Owner:  owner,
		Entry:  traceEntryScheduledPrompt,
		Stream: traceStreamJSON,
	}
	if err := s.journal.record(t); err != nil {
		return err
	}
	defer func() {
		if recover() != nil {
			t.Status = 500
			t.ErrorKind = errorKindInternal
			retErr = errors.New("scheduled prompt panic")
		} else {
			t.Status = status(retErr)
			t.ErrorKind = classifyError(t, retErr)
		}
		t.Duration = time.Since(t.Start).Microseconds()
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
	service := s.chatService(t, owner, conv, snap, nil, nil, false)
	service.Store = scheduledConversation{
		convStore: convStore{s.store, owner, conv}, store: st, task: task, next: next, terminal: terminal,
	}
	_, _, err = service.Reply(ctx, prompt, nil)
	return err
}

// A persisted schedule is authoritative even when a model later claims it
// cannot send proactive messages. Report only successful creations, without
// suppressing the model's response to unrelated operations in a mixed turn.
func scheduleReceipt(rows []scheduledItem, results []chat.ToolResult) string {
	if len(rows) == 0 {
		return ""
	}
	failed := 0
	for _, r := range results {
		switch r.Call.Name {
		case "schedule_list", "google_accounts":
		case "schedule_create":
			if r.Failed {
				failed++
			}
		default:
			return ""
		}
	}
	var b strings.Builder
	b.WriteString("已设置定时任务。服务器会自动执行并把结果发到对话，关闭 App 也能运行。\n")
	for _, row := range rows {
		label := "执行任务"
		if row.Kind == schedule.Reminder {
			label = "提醒"
		}
		fmt.Fprintf(&b, "\n- %s「%s」· 下次执行时间为北京时间 %s", label, digestText(clipRunes(strings.Join(strings.Fields(row.Text), " "), 60)), row.NextRunAt.In(schedule.China).Format("01-02 15:04"))
	}
	if failed > 0 {
		fmt.Fprintf(&b, "\n\n另有 %d 项未能创建，请在定时任务中核对。", failed)
	}
	return b.String()
}

// High-precision guard against a model repeating a false claim that the server
// cannot run scheduled jobs or send proactive messages.
var scheduleDenialPattern = regexp.MustCompile(`(?is)(?:(?:不能|无法|没法|不支持|缺乏|没有权限).{0,24}(?:创建|设置|执行|运行)?(?:真正的)?(?:自动化?|后台)?(?:定时任务|周期任务|自动任务|自动触发|后台自动)|(?:系统|目前|现在).{0,10}没有.{0,16}(?:自动|定时).{0,16}(?:运行|执行|触发|机制)|(?:无法|不能|没法).{0,24}(?:主动通知|主动发送消息|主动发消息|没有发起对话的情况下主动)|(?:需要|请).{0,16}(?:每天|定时|那个时间点|上午|下午).{0,14}手动.{0,16}(?:输入|发送)|(?:cannot|can't|unable to|lack permission to|don't have the ability to).{0,40}(?:create|set up|run|execute).{0,25}(?:scheduled task|cron|automated task|background task)|(?:cannot|can't|unable to).{0,35}(?:proactively notify|send proactive|message you without you))`)

func scheduleCapabilityDenial(answer string) bool {
	return scheduleDenialPattern.MatchString(answer)
}

func (s *store) correctScheduleDenial(ctx context.Context, owner int64, answer string) string {
	if !scheduleCapabilityDenial(answer) {
		return ""
	}
	rows, err := s.scheduledList(ctx, owner, schedListLimit)
	if err != nil {
		return ""
	}
	var active, paused []scheduledItem
	for _, row := range rows {
		switch row.Status {
		case "active":
			active = append(active, row)
		case "paused":
			paused = append(paused, row)
		}
	}
	var b strings.Builder
	b.WriteString("纠正一下：系统支持服务器端后台定时任务和主动消息投递（关闭 App 也会自动运行，结果发回对话；已配置 Bark/APNs 时也会推送提醒）。")
	if len(active) > 0 {
		b.WriteString("\n\n当前进行中的定时任务：")
		for _, row := range active {
			label := "执行任务"
			switch row.Kind {
			case schedule.Reminder:
				label = "提醒"
			case gmailBriefKind:
				label = "Gmail 早晚报"
			}
			text := digestText(clipRunes(strings.Join(strings.Fields(row.Text), " "), 60))
			fmt.Fprintf(&b, "\n- %s「%s」（%s）· 下次执行时间为北京时间 %s", label, text, row.Spec, row.NextRunAt.In(schedule.China).Format("01-02 15:04"))
		}
	} else {
		b.WriteString("\n\n你目前没有进行中的定时任务。不需要每天手动发指令，可以直接开启：")
	}
	if len(paused) > 0 {
		fmt.Fprintf(&b, "\n\n另有 %d 个任务处于暂停状态，可在「定时任务」中恢复。", len(paused))
	}
	hasBrief := false
	for _, row := range active {
		if row.Kind == gmailBriefKind {
			hasBrief = true
			break
		}
	}
	if !hasBrief {
		b.WriteString("\n\n如需每天北京时间 09:00 和 18:00 自动整理多个 Gmail 邮箱并合并发送摘要，请在「菜单 → 定时任务 → 新建 → Gmail 早晚报」中勾选邮箱，或在对话中发送「开启 Gmail 早晚报 邮箱1, 邮箱2」。")
	}
	return b.String()
}
