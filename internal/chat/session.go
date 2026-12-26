package chat

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"personal-agent/internal/memory"
	"personal-agent/internal/observe"
)

type Turn struct {
	at       time.Time
	Project  string `json:"-"`
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

type Evidence struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Date    string `json:"date"`
	Snippet string `json:"snippet"`
}

type Request struct {
	Summary    string `json:"summary,omitempty"`
	Stage      string `json:"stage,omitempty"`
	PlanMemory bool   `json:"plan_memory,omitempty"`
	PlanSearch bool   `json:"plan_search,omitempty"`
	// Stream asks a capable upstream for incremental answer fragments. The
	// caller opts in through WithDelta; adapters fall back to one-shot replies.
	Stream   bool       `json:"stream,omitempty"`
	Memories []string   `json:"memories,omitempty"`
	History  []Turn     `json:"history,omitempty"`
	Question string     `json:"question"`
	Sources  []Evidence `json:"sources,omitempty"`
}

// Model is declared by its consumer. A fake and the Codex adapter both satisfy it.
type Model interface {
	Complete(context.Context, Request) (string, error)
}

const MaxTurns = 6

var ErrConflict = errors.New("同一会话已在其他进程更新，本次未写入，请用 /history 核对后重试")

type Snapshot struct {
	Revision int64
	History  []Turn
}

type Store interface {
	Load(context.Context, string) (Snapshot, error)
	Commit(context.Context, string, int64, *Turn) error
}

// Session belongs to a single sequential CLI loop.
type Session struct {
	Memory  *memory.Service
	Project string
	Model   Model
	Store   Store
	ID      string
	temp    map[string]Snapshot
}

// Keep the original unscoped IDs. Never carry a previous project's dialogue into this one.
func (s *Session) storageID() string {
	if s.Project == "" {
		return s.ID
	}
	return fmt.Sprintf("project-%x", sha256.Sum256([]byte(s.ID+"\x00"+s.Project)))
}

func (s *Session) Load(ctx context.Context) (Snapshot, error) {
	if s.Store == nil {
		return s.temp[s.storageID()], nil
	}
	return s.Store.Load(ctx, s.storageID())
}

func (s *Session) Reset(ctx context.Context) error {
	if s.Store == nil {
		id := s.storageID()
		if s.temp != nil {
			s.temp[id] = Snapshot{Revision: s.temp[id].Revision + 1}
		}
		return nil
	}
	snap, err := s.Load(ctx)
	if err != nil {
		return err
	}
	return s.Store.Commit(ctx, s.storageID(), snap.Revision, nil)
}

func (s *Session) Reply(ctx context.Context, question string, sources []Evidence) (string, error) {
	if strings.TrimSpace(question) == "" {
		return "", fmt.Errorf("请输入问题")
	}
	if len([]rune(question)) > 8000 {
		return "", fmt.Errorf("问题超过 8000 字")
	}
	req := Request{Question: question, Sources: sources}
	var revision int64
	// A knowledge question is isolated so snippets don't enter later chat turns.
	if len(sources) == 0 {
		snap, err := observe.Measure(ctx, "history", func() (Snapshot, error) { return s.Load(ctx) })
		if err != nil {
			return "", err
		}
		req.History = snap.History
		req.Summary = s.conversationSummary(ctx, snap.Revision)
		revision = snap.Revision
		if s.Memory != nil {
			before := time.Now()
			req.Memories, err = s.Memory.Context(ctx, s.Project, question)
			observe.Step(ctx, "memory", before, err, len(req.Memories))
			if err != nil {
				return "", fmt.Errorf("读取长期记忆失败：%w", err)
			}
		}
	}
	answer, err := observe.Measure(ctx, "model", func() (string, error) { return s.Model.Complete(ctx, req) })
	if err != nil {
		return "", err
	}
	answer = strings.TrimSpace(answer)
	if answer == "" {
		return "", fmt.Errorf("模型返回空内容")
	}
	if len(sources) == 0 {
		if s.Store != nil {
			before := time.Now()
			err := s.Store.Commit(ctx, s.storageID(), revision, &Turn{Question: question, Answer: answer, Project: s.Project})
			observe.Step(ctx, "commit", before, err, 0)
			if err != nil {
				return "", fmt.Errorf("无法确认会话保存结果，请先用 /history 检查：%w", err)
			}
			if s.Memory != nil {
				if _, ok := memory.Extract(question, s.Project); ok {
					s.Memory.Wake()
				}
			}
			return answer, nil
		}
		s.appendTemporary(question, answer)
	}
	return answer, nil
}

func (s *Session) appendTemporary(question, answer string) {
	if s.temp == nil {
		s.temp = make(map[string]Snapshot)
	}
	id := s.storageID()
	snap := s.temp[id]
	snap.Revision++
	snap.History = append(snap.History, Turn{Question: question, Answer: answer, at: time.Now()})
	if len(snap.History) > MaxTurns {
		snap.History = snap.History[len(snap.History)-MaxTurns:]
	}
	s.temp[id] = snap
}
