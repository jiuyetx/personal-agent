package postgres

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/cli"
	"personal-agent/internal/knowledge"
)

// Measure command dispatch through response formatting on the cloud VM.
// Chat sessions and the embedding cache live in a disposable database.
func TestQwenLatency(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 9*time.Minute)
	defer cancel()
	model, open := qwenTest(t, ctx)
	db := open()
	defer db.Close()

	const warmup, samples = 3, 30
	const ragQuestion = "/agent 茶会在哪里举办？要带什么颜色的杯子？"
	validRAG := func(out string) bool {
		answer, _, _ := strings.Cut(out, "\n")
		return strings.Contains(answer, "松树厅") && strings.Contains(answer, "蓝") && strings.Contains(answer, "[tea-001]")
	}
	for _, item := range []struct {
		name, line string
		workers    int
		valid      func(string) bool
	}{
		{"search", "/search 茶会", 1, func(out string) bool {
			return strings.Contains(out, "[tea-001]")
		}},
		{"chat", "请只回复 OK", 1, func(out string) bool {
			for line := range strings.SplitSeq(out, "\n") {
				if answer, ok := strings.CutPrefix(line, "助手 > "); ok {
					return strings.EqualFold(strings.TrimSpace(answer), "OK")
				}
			}
			return false
		}},
		{"rag", ragQuestion, 1, validRAG},
		{"rag_c2", ragQuestion, 2, validRAG},
	} {
		t.Run(item.name, func(t *testing.T) {
			runOne := func(i int) {
				var out strings.Builder
				var queueMS, admissions atomic.Int64
				bridge := model
				bridge.ObserveQueue = func(wait time.Duration) {
					queueMS.Add(wait.Milliseconds())
					admissions.Add(1)
				}
				app := cli.App{
					Index: knowledge.Index{File: "sample.ndjson"}, Out: &out, Limit: 5,
					Session: chat.Session{ID: fmt.Sprintf("latency-%s-%d", item.name, i), Model: bridge, Store: db},
				}
				start := time.Now()
				err := app.Execute(ctx, item.line)
				ms := float64(time.Since(start)) / float64(time.Millisecond)
				if n := admissions.Load(); n > 0 {
					t.Logf("PERF_QUEUE %s %d %d %d", item.name, i, queueMS.Load(), n)
				}
				t.Logf("PERF %s %d %.3f %t %t", item.name, i, ms, err == nil, err == nil && item.valid(out.String()))
			}
			for i := -warmup; i < 0; i++ {
				runOne(i)
			}
			start := time.Now()
			var workers sync.WaitGroup
			for worker := range item.workers {
				workers.Go(func() {
					for i := worker; i < samples && ctx.Err() == nil; i += item.workers {
						runOne(i)
					}
				})
			}
			workers.Wait()
			if err := ctx.Err(); err != nil {
				t.Fatal(err)
			}
			t.Logf("PERF_WALL %s %.3f", item.name, float64(time.Since(start))/float64(time.Millisecond))
		})
	}
}
