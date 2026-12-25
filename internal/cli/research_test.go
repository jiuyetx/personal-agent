package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/knowledge"
	"personal-agent/internal/semantic"
)

func TestResearchSearchPlan(t *testing.T) {
	overlong := "茶会" + strings.Repeat("归", 127)
	for _, tc := range []struct {
		name     string
		question string
		status   int
		plan     string
		wantHit  bool
	}{
		{"gateway error", "茶会", http.StatusServiceUnavailable, "", true},
		{"model not ready", "茶会", http.StatusFailedDependency, "", true},
		{"tool call rejected", "茶会", http.StatusUnprocessableEntity, "", true},
		{"rewrite too long", "茶会", http.StatusOK, overlong, true},
		{"no match after discarding an overlong rewrite", "木星", http.StatusOK, overlong, false},
		{"accepted rewrite", "聚会地点", http.StatusOK, "茶会", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var plans, answers atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req chat.Request
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if req.PlanSearch {
					plans.Add(1)
					if req.Question != tc.question || req.PlanMemory || len(req.Sources) != 0 {
						t.Errorf("unexpected planning request: %+v", req)
					}
					w.WriteHeader(tc.status)
					io.WriteString(w, tc.plan)
					return
				}
				answers.Add(1)
				if !strings.HasPrefix(req.Question, tc.question+"\n") || len(req.Sources) != 1 || req.Sources[0].ID != "tea-001" {
					t.Errorf("unexpected answer request: %+v", req)
				}
				io.WriteString(w, "茶会在松树厅 [tea-001]")
			}))
			defer server.Close()

			var out bytes.Buffer
			app := App{
				Out:     &out,
				Index:   knowledge.Index{File: "../../testdata/sample.ndjson"},
				Session: chat.Session{Model: chat.Bridge{URL: server.URL, Key: "test"}},
			}
			if err := app.Execute(t.Context(), "/agent "+tc.question); err != nil {
				t.Fatal(err)
			}
			wantAnswers, wantText := int32(0), "精选笔记中没有找到相关内容。"
			if tc.wantHit {
				wantAnswers, wantText = 1, "茶会在松树厅 [tea-001]"
			}
			if plans.Load() != 1 || answers.Load() != wantAnswers || !strings.Contains(out.String(), wantText) {
				t.Fatalf("plans=%d answers=%d output=%q", plans.Load(), answers.Load(), out.String())
			}
		})
	}
}

func TestResearchSearchPlanCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chat.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.PlanSearch {
			t.Errorf("unexpected bridge request: %+v, %v", req, err)
		}
		cancel()
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	var out bytes.Buffer
	app := App{
		Out: &out,
		// An empty index path would fail if cancellation fell through to retrieval.
		Session: chat.Session{Model: chat.Bridge{URL: server.URL, Key: "test"}},
	}
	if err := app.Execute(ctx, "/agent 茶会"); !errors.Is(err, context.Canceled) || out.Len() != 0 {
		t.Fatalf("err=%v output=%q", err, out.String())
	}
}

type researchScoringStore struct {
	chat.Store
	score func(context.Context, string, []semantic.Doc) ([]float64, error)
}

func (s researchScoringStore) Scores(ctx context.Context, q string, docs []semantic.Doc) ([]float64, error) {
	return s.score(ctx, q, docs)
}

type researchModelFunc func(context.Context, chat.Request) (string, error)

func (f researchModelFunc) Complete(ctx context.Context, req chat.Request) (string, error) {
	return f(ctx, req)
}

func TestResearchPlanTimeoutDiscardsLateKeywords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parent := t.Context()
		start := time.Now()
		model := researchModelFunc(func(ctx context.Context, req chat.Request) (string, error) {
			if !req.PlanSearch || req.Question != "茶会" {
				t.Fatalf("unexpected planning request: %+v", req)
			}
			<-ctx.Done()
			return "茶会", nil
		})
		got := planSearch(parent, model, "茶会")
		if elapsed := time.Since(start); got != "" || parent.Err() != nil || elapsed != researchPlanTimeout {
			t.Fatalf("keywords=%q, parent error=%v, elapsed=%v", got, parent.Err(), elapsed)
		}
	})
}

func TestResearchVectorTimeoutPreservesAnswerBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		score := func(ctx context.Context, q string, docs []semantic.Doc) ([]float64, error) {
			if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(start.Add(researchVectorTimeout)) {
				t.Fatalf("vector deadline = %v, present = %t", deadline, ok)
			}
			if q != "茶会" || len(docs) != 1 {
				t.Fatalf("unexpected vector query %q with %d documents", q, len(docs))
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		answer := researchModelFunc(func(ctx context.Context, req chat.Request) (string, error) {
			if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(start.Add(researchTimeout)) {
				t.Fatalf("answer deadline = %v, present = %t", deadline, ok)
			}
			if len(req.Sources) != 1 || req.Sources[0].ID != "tea-001" {
				t.Fatalf("unexpected answer sources: %+v", req.Sources)
			}
			return "松树厅 [tea-001]", ctx.Err()
		})
		var out bytes.Buffer
		app := App{
			Out:     &out,
			Index:   knowledge.Index{File: "../../testdata/sample.ndjson"},
			Project: "demo",
			Session: chat.Session{Model: answer, ID: "fixture", Store: researchScoringStore{score: score}},
		}
		if err := app.Execute(t.Context(), "/agent 茶会"); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed != researchVectorTimeout || !strings.Contains(out.String(), "松树厅 [tea-001]") {
			t.Fatalf("elapsed=%v output=%q", elapsed, out.String())
		}
	})
}

func TestResearchVectorParentCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	score := func(ctx context.Context, _ string, _ []semantic.Doc) ([]float64, error) {
		cancel()
		return nil, ctx.Err()
	}
	var out bytes.Buffer
	model := &recorder{}
	app := App{
		Out:     &out,
		Index:   knowledge.Index{File: "../../testdata/sample.ndjson"},
		Session: chat.Session{Model: model, ID: "fixture", Store: researchScoringStore{score: score}},
	}
	if err := app.Execute(ctx, "/agent 茶会"); !errors.Is(err, context.Canceled) || out.Len() != 0 || len(model.requests) != 0 {
		t.Fatalf("err=%v output=%q answer calls=%d", err, out.String(), len(model.requests))
	}
}

func TestResearchCodexUsesMatchedPassage(t *testing.T) {
	dir := t.TempDir()
	captured := filepath.Join(dir, "request.txt")
	t.Setenv("PATH", dir)
	t.Setenv("PERSONAL_AGENT_TEST_CODEX_REQUEST", captured)
	script := "#!/bin/sh\n/bin/cat > \"$PERSONAL_AGENT_TEST_CODEX_REQUEST\"\nprintf '松树厅 [tea-001]\\n'\n"
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	indexPath := filepath.Join(dir, "notes.ndjson")
	body := "茶会在松树厅。" + strings.Repeat("舒适", 194) + "请带蓝色杯子。"
	note, err := json.Marshal(knowledge.Note{ID: "tea-001", Title: "地点", Path: "茶会.md", Text: body})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(indexPath, note, 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	app := App{
		Out:     &out,
		Index:   knowledge.Index{File: indexPath},
		Session: chat.Session{Model: chat.Codex{}},
	}
	if err := app.Execute(t.Context(), "/agent 茶会"); err != nil {
		t.Fatal(err)
	}
	prompt, err := os.ReadFile(captured)
	if err != nil {
		t.Fatal(err)
	}
	_, payload, _ := bytes.Cut(prompt, []byte("\n"))
	var req chat.Request
	if err := json.Unmarshal(payload, &req); err != nil {
		t.Fatal(err)
	}
	if len(req.Sources) != 1 || req.Sources[0].Snippet != string([]rune(body)[:360]) {
		t.Fatalf("unexpected Codex evidence: %+v", req.Sources)
	}
}
