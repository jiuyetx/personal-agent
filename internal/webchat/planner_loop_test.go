package webchat

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"personal-agent/internal/chat"
)

type spyPlanStore struct {
	storage
	plan      *chatPlan
	loadCalls atomic.Int32
	saveCalls atomic.Int32
}

func (s *spyPlanStore) planLoad(_ context.Context, _ int64, _ string) (chatPlan, error) {
	s.loadCalls.Add(1)
	if s.plan == nil {
		return chatPlan{}, errMissing
	}
	return *s.plan, nil
}

func (s *spyPlanStore) planSave(_ context.Context, p chatPlan) error {
	s.saveCalls.Add(1)
	cp := p
	s.plan = &cp
	return nil
}

func (s *spyPlanStore) planDelete(_ context.Context, _ int64, _ string) error {
	s.plan = nil
	return nil
}

func (s *spyPlanStore) memories(context.Context, int64) ([]memoryEntry, error) { return nil, nil }

func TestPlannerLoopFastPathZeroPlanDBQueries(t *testing.T) {
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message":{"role":"assistant","content":"2"},"done":true}`))
	}))
	defer model.Close()

	spy := &spyPlanStore{
		plan: &chatPlan{
			OwnerID:        1001,
			ConversationID: strings.Repeat("a", 32),
			Status:         planStatusAwaitingClarification,
			SourceRevision: 1,
			ExpiresAt:      time.Now().UTC().Add(planTTL),
			Payload: chatPlanPayload{
				Goal:  "安排周末",
				Steps: []chatPlanStep{{Index: 1, Title: "s1"}, {Index: 2, Title: "s2"}},
			},
		},
	}
	s := testServer(t, spy, model.URL)
	s.fast = "fast-4b"
	s.tools = true

	tr := &trace{ID: randomID(), Start: time.Now()}
	ans, err := s.infer(t.Context(), tr, 1001, nil, nil, "1+1等于几？", strings.Repeat("a", 32), nil, nil, false)
	if err != nil || ans != "2" {
		t.Fatalf("fast path failed: ans=%q err=%v", ans, err)
	}
	if spy.loadCalls.Load() != 0 {
		t.Fatalf("fast path violated 0 DB query red line: planLoad called %d times", spy.loadCalls.Load())
	}
	if spy.saveCalls.Load() != 0 {
		t.Fatalf("fast path should not save plan: planSave called %d times", spy.saveCalls.Load())
	}
}

func TestPlannerLoopClarificationChoiceResumesToolLoop(t *testing.T) {
	var sawToolSchema atomic.Bool
	var sawChoiceContext atomic.Bool
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Tools    []json.RawMessage `json:"tools"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.Tools) > 0 {
			sawToolSchema.Store(true)
		}
		for _, m := range req.Messages {
			if strings.Contains(m.Content, "偏安静室内") && strings.Contains(m.Content, "Active read-only task plan") {
				sawChoiceContext.Store(true)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message":{"role":"assistant","content":"好的，按偏安静室内方向为你安排周末。"},"done":true}`))
	}))
	defer model.Close()

	conv := strings.Repeat("b", 32)
	spy := &spyPlanStore{
		plan: &chatPlan{
			OwnerID:        1001,
			ConversationID: conv,
			Status:         planStatusAwaitingClarification,
			SourceRevision: 3,
			ExpiresAt:      time.Now().UTC().Add(planTTL),
			Payload: chatPlanPayload{
				Goal:        "帮我安排周末",
				CurrentStep: 1,
				Steps: []chatPlanStep{
					{Index: 1, Title: "确认偏好", Status: planStepRunning},
					{Index: 2, Title: "查询空闲与天气", Status: planStepPending},
					{Index: 3, Title: "生成建议", Status: planStepPending},
				},
				ClarifyOptions: []planClarifyOption{
					{ChoiceID: "c1", Label: "偏安静室内", Params: map[string]string{"pace": "indoor"}},
				},
			},
		},
	}
	s := testServer(t, spy, model.URL)
	s.fast = "fast-4b"
	s.tools = true

	timeline := &timelineWrite{
		owner:  1001,
		choice: &suggestionChoice{Revision: 3, Options: []int{1}},
	}
	ctx := context.WithValue(t.Context(), timelineWriteKey{}, timeline)
	tr := &trace{ID: randomID(), Start: time.Now()}
	ans, err := s.infer(ctx, tr, 1001, []chat.Turn{{Question: "帮我安排周末", Answer: "你偏好室内还是户外？"}}, nil, "偏安静室内", conv, nil, nil, false)
	if err != nil || !strings.Contains(ans, "偏安静室内") {
		t.Fatalf("clarification resume failed: ans=%q err=%v", ans, err)
	}
	if !sawToolSchema.Load() {
		t.Fatal("expected clarification choice to resume s.inferTools with tool schema")
	}
	if !sawChoiceContext.Load() {
		t.Fatal("expected resumed plan context block with user clarification choice in system extras")
	}
	if spy.saveCalls.Load() != 1 || spy.plan.Status != planStatusDone {
		t.Fatalf("expected plan to be saved as done after clean completion, saves=%d status=%q", spy.saveCalls.Load(), spy.plan.Status)
	}
}

func TestPlannerLoopOrdinaryChoiceStaysOnOneShotPath(t *testing.T) {
	var sawToolSchema atomic.Bool
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Tools []json.RawMessage `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.Tools) > 0 {
			sawToolSchema.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message":{"role":"assistant","content":"继续展开说明。"},"done":true}`))
	}))
	defer model.Close()

	conv := strings.Repeat("c", 32)
	// Stored plan has mismatched source_revision (2 != 5), so ordinary suggestion click must NOT resume tools.
	spy := &spyPlanStore{
		plan: &chatPlan{
			OwnerID:        1001,
			ConversationID: conv,
			Status:         planStatusAwaitingClarification,
			SourceRevision: 2,
			ExpiresAt:      time.Now().UTC().Add(planTTL),
			Payload: chatPlanPayload{
				Goal:  "旧计划",
				Steps: []chatPlanStep{{Index: 1, Title: "s1"}, {Index: 2, Title: "s2"}},
			},
		},
	}
	s := testServer(t, spy, model.URL)
	s.fast = "fast-4b"
	s.tools = true

	timeline := &timelineWrite{
		owner:  1001,
		choice: &suggestionChoice{Revision: 5, Options: []int{1}},
	}
	ctx := context.WithValue(t.Context(), timelineWriteKey{}, timeline)
	tr := &trace{ID: randomID(), Start: time.Now()}
	if _, err := s.infer(ctx, tr, 1001, nil, nil, "展开讲讲第二点", conv, nil, nil, false); err != nil {
		t.Fatalf("ordinary choice failed: %v", err)
	}
	if sawToolSchema.Load() {
		t.Fatal("ordinary suggestion click must stay on non-tool one-shot path")
	}
}

func TestStreamProgressPlanStepFields(t *testing.T) {
	var emitted []map[string]any
	p := &streamProgress{
		send: func(event string, value any) error {
			if event == "status" {
				raw, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				var m map[string]any
				if err := json.Unmarshal(raw, &m); err != nil {
					t.Fatal(err)
				}
				emitted = append(emitted, m)
			}
			return nil
		},
		cancel: func() {},
	}

	// Without active plan, plan_step / plan_total are omitted in JSON.
	p.report("received", "")
	if _, hasStep := emitted[0]["plan_step"]; hasStep {
		t.Fatalf("non-plan status must omit plan_step: %+v", emitted[0])
	}
	if _, hasTotal := emitted[0]["plan_total"]; hasTotal {
		t.Fatalf("non-plan status must omit plan_total: %+v", emitted[0])
	}

	// Valid plan step (2/4) is emitted alongside sequential step counter.
	p.setPlan(2, 4)
	p.report("tool", "memory_search")
	if emitted[1]["step"] != float64(2) || emitted[1]["plan_step"] != float64(2) || emitted[1]["plan_total"] != float64(4) || emitted[1]["label"] != "正在回忆相关信息" {
		t.Fatalf("unexpected plan status: %+v", emitted[1])
	}

	// Out-of-bounds plan total (>6) is rejected and cleared.
	p.setPlan(1, 9)
	p.report("answering", "")
	if _, hasStep := emitted[2]["plan_step"]; hasStep {
		t.Fatalf("out-of-bounds plan should be cleared: %+v", emitted[2])
	}
}

func TestPlannerBypassEnvDisablesDelegation(t *testing.T) {
	t.Setenv("WEBCHAT_NO_PLANNER", "1")
	dp := classifyDelegation("帮我把周末安排得舒服点")
	if dp.ShouldPlan {
		t.Fatal("WEBCHAT_NO_PLANNER=1 must disable delegation planning")
	}
}
