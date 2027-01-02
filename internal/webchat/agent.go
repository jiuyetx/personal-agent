package webchat

import (
	"context"
	"time"

	"personal-agent/internal/chat"
)

// convStore adapts one owner's encrypted conversation to chat.Store. The
// owner and conversation are fixed at construction, so a store call can
// never touch another user's data. Commit maps the loaded revision onto
// appendTurn's compare-and-swap on conversations.revision, preserving the
// existing optimistic-concurrency behavior.
type convStore struct {
	s     storage
	owner int64
	id    string
}

func (c convStore) Load(ctx context.Context, _ string) (chat.Snapshot, error) {
	turns, err := c.s.history(ctx, c.owner, c.id, 0)
	if err != nil {
		return chat.Snapshot{}, err
	}
	return snapshotOf(turns), nil
}

func (c convStore) Commit(ctx context.Context, _ string, rev int64, ct *chat.Turn) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ct == nil {
		// chat.Store uses a nil turn to mark a reset; the closest webchat
		// equivalent is removing the conversation.
		return c.s.remove(ctx, c.owner, c.id)
	}
	value := turn{Revision: rev + 1, Question: ct.Question, Answer: ct.Answer}
	if w, ok := ctx.Value(timelineWriteKey{}).(*timelineWrite); ok {
		if appender, ok := c.s.(timelineTurnAppender); ok {
			return appender.appendTimelineTurn(ctx, c.id, w, value)
		}
	}
	return c.s.appendTurn(ctx, c.owner, c.id, value)
}

// snapshotOf converts stored turns into a chat snapshot. Turns arrive in
// ascending revision order, so the last one carries the current revision.
func snapshotOf(h []turn) chat.Snapshot {
	snap := chat.Snapshot{History: make([]chat.Turn, 0, len(h))}
	for _, t := range h {
		if !isInterestTurn(t) && !isGreetingTurn(t) {
			snap.History = append(snap.History, chat.Turn{Question: t.Question, Answer: t.Answer})
		}
		snap.Revision = t.Revision
	}
	return snap
}

func memoryTexts(entries []memoryEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Content)
	}
	return out
}

// traceStage maps the shared pipeline stages onto the webchat trace. The
// model stage keeps its historical "ollama.chat" label; stage counts are not
// part of the webchat span format.
func traceStage(t *trace) func(context.Context, string, func(context.Context) (int, error)) error {
	return func(ctx context.Context, name string, run func(context.Context) (int, error)) error {
		label := name
		if name == "model" {
			label = "ollama.chat"
		}
		return t.step(label, func() error {
			_, err := run(ctx)
			return err
		})
	}
}

type turnPlanWriteKey struct{}

type turnPlanWrite struct {
	owner      int64
	conv       string
	revision   int64
	plan       *chatPlan
	freshTaint bool
}

type plannedChatService struct {
	*chat.Service
	write turnPlanWrite
}

func (s *plannedChatService) Reply(ctx context.Context, question string, sources []chat.Evidence) (string, int64, error) {
	ctx = context.WithValue(ctx, turnPlanWriteKey{}, &s.write)
	return s.Service.Reply(ctx, question, sources)
}

// chatService wires one chat request into the shared chat.Service pipeline.
// The snapshot is preloaded by the caller so history validation still happens
// before any stream starts; memories stay best-effort as before.
func (s *server) chatService(t *trace, owner int64, conv string, snap chat.Snapshot, emit func(string) error, events func(string, any) error, device bool) *plannedChatService {
	service := &chat.Service{
		Store:          convStore{s.store, owner, conv},
		ID:             conv,
		Snapshot:       &snap,
		MemoryOptional: true,
		Stage:          traceStage(t),
		Memories: func(ctx context.Context, question string) ([]string, error) {
			entries, err := s.store.memories(ctx, owner)
			if err != nil {
				return nil, err
			}
			return memoryTexts(personalMemories(entries, question, memoryPromptCount)), nil
		},
		Answer: func(ctx context.Context, req chat.Request) (string, error) {
			extras := s.contextBlocks(ctx, t, owner, conv, snap.Revision, req.Question)
			ctx = context.WithValue(ctx, chatExtrasKey{}, extras)
			if w, ok := ctx.Value(timelineWriteKey{}).(*timelineWrite); ok && w.prompt != "" {
				req.Question = w.prompt
			}
			answer, err := s.infer(ctx, t, owner, req.History, req.Memories, req.Question, conv, emit, events, device)
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return answer, err
		},
	}
	return &plannedChatService{Service: service, write: turnPlanWrite{owner: owner, conv: conv, revision: snap.Revision + 1}}
}

type scheduledConversation struct {
	convStore
	store    *store
	task     schedRow
	next     time.Time
	terminal string
}

func (c scheduledConversation) Commit(ctx context.Context, _ string, rev int64, answer *chat.Turn) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if answer == nil {
		return errInvalid
	}
	return c.store.scheduledDeliver(ctx, c.owner, c.task.ID, c.id,
		turn{Revision: rev + 1, Question: answer.Question, Answer: answer.Answer}, c.task.NextRunAt, c.next, c.terminal)
}
