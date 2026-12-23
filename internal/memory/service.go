package memory

import (
	"context"
	"fmt"
	"personal-agent/internal/semantic"
	"time"
)

type Repository interface {
	List(context.Context) ([]Item, error)
	Save(context.Context, Item) (Item, error)
	Review(context.Context, int64, bool) error
	Import(context.Context, []Item) (int, error)
	Drain(context.Context) error
}

// The worker runs in one goroutine. A channel wakes it; PostgreSQL owns the jobs.
type Service struct {
	DB    Repository
	Dir   string
	queue chan chan error
	done  chan struct{}
	warn  func(error)
}

func Start(db Repository, dir string, warn func(error)) *Service {
	s := &Service{DB: db, Dir: dir, queue: make(chan chan error, 1), done: make(chan struct{}), warn: warn}
	go s.run()
	s.Wake()
	return s
}

func (s *Service) run() {
	defer close(s.done)
	var last error
	for reply := range s.queue {
		if reply != nil {
			reply <- last
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		last = s.DB.Drain(ctx)
		if last == nil {
			if _, err := s.Sync(ctx, false); err != nil {
				s.warn(fmt.Errorf("Obsidian 展示页未更新：%w", err))
			}
		} else {
			s.warn(fmt.Errorf("记忆任务暂未完成，下次启动重试：%w", last))
		}
		cancel()
	}
}

// Only the CLI loop produces notifications. A queued wake-up covers all committed work.
func (s *Service) Wake() {
	select {
	case s.queue <- nil:
	default:
	}
}
func (s *Service) Close() { close(s.queue); <-s.done }

func (s *Service) Wait(ctx context.Context) error {
	result := make(chan error, 1)
	select {
	case s.queue <- result:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) Context(ctx context.Context, project, question string) ([]string, error) {
	return s.Search(ctx, project, question, true)
}
func (s *Service) Search(ctx context.Context, project, question string, standing bool) ([]string, error) {
	if err := s.Wait(ctx); err != nil {
		return nil, err
	}
	items, err := s.DB.List(ctx)
	if err != nil {
		return nil, err
	}
	scores := map[int64]float64{}
	if scorer, ok := s.DB.(semantic.Scorer); ok {
		var docs []semantic.Doc
		now := time.Now()
		for _, m := range items {
			if m.Status == "active" && (m.Scope == Global || m.Scope == project) && (m.Expires == nil || m.Expires.After(now)) && m.Validate() == nil {
				docs = append(docs, m.Document())
			}
		}
		if len(docs) > 0 {
			sub, cancel := context.WithTimeout(ctx, 8*time.Second)
			sim, e := scorer.Scores(sub, question, docs)
			cancel()
			if e == nil && len(sim) == len(docs) {
				for j, d := range docs {
					scores[d.MemoryID] = sim[j]
				}
			}
			// Recheck visibility after the round trip, including concurrent edits and /forget.
			items, err = s.DB.List(ctx)
			if err != nil {
				return nil, err
			}
		}
	}
	return rank(items, project, question, time.Now(), scores, standing), nil
}
func (m Item) Document() semantic.Doc {
	return semantic.Doc{Text: m.Topic + " " + m.Value, MemoryID: m.ID}
}
