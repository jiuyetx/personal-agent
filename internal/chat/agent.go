package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"personal-agent/internal/observe"
)

// Service runs one conversational turn through the pipeline shared by the
// CLI, WeChat and webchat transports: load the stored snapshot, assemble the
// request (history, rolling summary, long-term memories), invoke the model —
// one-shot or through the tool loop — and commit the new turn under the
// snapshot's revision.
//
// Like Session, a Service belongs to a single sequential conversation and is
// not safe for concurrent Reply calls.
type Service struct {
	// Store persists turns with optimistic revision checks. When nil, Temp
	// (or an internal map) keeps process-local snapshots keyed by ID.
	Store Store
	// Temp is the snapshot map used when Store is nil. A façade may share its
	// own map so its Load/Reset keep seeing the same history.
	Temp    map[string]Snapshot
	ID      string
	Project string

	// Memories, when set, supplies long-term context lines for the question.
	// Its error fails the reply unless MemoryOptional is set, in which case
	// the failure is recorded and the reply continues without memories.
	Memories       func(context.Context, string) ([]string, error)
	MemoryOptional bool
	// Summarize, when set, returns condensed context for the loaded revision.
	Summarize func(context.Context, int64) string

	// Snapshot, when non-nil, is used verbatim instead of loading through
	// Store and the "history" stage is skipped. Callers that must trace or
	// validate the load themselves (webchat) preset it.
	Snapshot *Snapshot

	// Stage, when set, wraps each pipeline stage ("history", "memory",
	// "model", "commit") for transport-specific tracing. run reports a
	// result count recorded on observe spans.
	Stage func(context.Context, string, func(context.Context) (int, error)) error

	// Answer performs the model call for an assembled request. Exactly one
	// of Answer, Agent or Model should be configured; Answer takes
	// precedence, then Agent (the tool loop), then Model (one-shot).
	Answer func(context.Context, Request) (string, error)
	Agent  *Agent
	Model  Model

	// AfterCommit, when set, runs after a successful Store commit.
	AfterCommit func(context.Context, string)

	temp map[string]Snapshot
}

func (s *Service) stage(ctx context.Context, name string, run func(context.Context) (int, error)) error {
	if s.Stage != nil {
		return s.Stage(ctx, name, run)
	}
	start := time.Now()
	n, err := run(ctx)
	observe.Step(ctx, name, start, err, n)
	return err
}

func (s *Service) snapshots() map[string]Snapshot {
	if s.Temp != nil {
		return s.Temp
	}
	if s.temp == nil {
		s.temp = make(map[string]Snapshot)
	}
	return s.temp
}

func (s *Service) load(ctx context.Context) (Snapshot, error) {
	if s.Store == nil {
		return s.snapshots()[s.ID], nil
	}
	return s.Store.Load(ctx, s.ID)
}

// Reply runs the full pipeline and returns the answer plus the revision the
// turn was committed at (0 when the turn was not persisted, for example a
// knowledge question isolated by sources).
func (s *Service) Reply(ctx context.Context, question string, sources []Evidence) (string, int64, error) {
	req := Request{Question: question, Sources: sources}
	var revision int64
	// A knowledge question is isolated so snippets don't enter later chat turns.
	if len(sources) == 0 {
		var snap Snapshot
		if s.Snapshot != nil {
			snap = *s.Snapshot
		} else {
			err := s.stage(ctx, "history", func(ctx context.Context) (int, error) {
				var e error
				snap, e = s.load(ctx)
				return 0, e
			})
			if err != nil {
				return "", 0, err
			}
		}
		req.History = snap.History
		if s.Summarize != nil {
			req.Summary = s.Summarize(ctx, snap.Revision)
		}
		revision = snap.Revision
		if s.Memories != nil {
			var mems []string
			err := s.stage(ctx, "memory", func(ctx context.Context) (int, error) {
				var e error
				mems, e = s.Memories(ctx, question)
				return len(mems), e
			})
			if err != nil {
				if !s.MemoryOptional {
					return "", 0, fmt.Errorf("读取长期记忆失败：%w", err)
				}
			} else {
				req.Memories = mems
			}
		}
	}
	var answer string
	err := s.stage(ctx, "model", func(ctx context.Context) (int, error) {
		var e error
		answer, e = s.respond(ctx, req)
		return 0, e
	})
	if err != nil {
		return "", 0, err
	}
	answer = strings.TrimSpace(answer)
	if answer == "" {
		return "", 0, fmt.Errorf("模型返回空内容")
	}
	if len(sources) != 0 {
		return answer, 0, nil
	}
	if s.Store != nil {
		next := revision + 1
		err := s.stage(ctx, "commit", func(ctx context.Context) (int, error) {
			return 0, s.Store.Commit(ctx, s.ID, revision, &Turn{Project: s.Project, Question: question, Answer: answer})
		})
		if err != nil {
			return "", 0, fmt.Errorf("无法确认会话保存结果，请先用 /history 检查：%w", err)
		}
		if s.AfterCommit != nil {
			s.AfterCommit(ctx, question)
		}
		return answer, next, nil
	}
	s.appendTemp(question, answer)
	return answer, revision + 1, nil
}

func (s *Service) respond(ctx context.Context, req Request) (string, error) {
	switch {
	case s.Answer != nil:
		return s.Answer(ctx, req)
	case s.Agent != nil:
		return s.Agent.Reply(ctx, req)
	case s.Model != nil:
		return s.Model.Complete(ctx, req)
	default:
		return "", errors.New("chat: no model configured")
	}
}

func (s *Service) appendTemp(question, answer string) {
	m := s.snapshots()
	snap := m[s.ID]
	snap.Revision++
	snap.History = append(snap.History, Turn{Question: question, Answer: answer, at: time.Now()})
	if len(snap.History) > MaxTurns {
		snap.History = snap.History[len(snap.History)-MaxTurns:]
	}
	m[s.ID] = snap
}
