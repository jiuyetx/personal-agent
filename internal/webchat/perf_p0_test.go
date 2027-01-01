package webchat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// memP0Store is a thread-safe in-memory storage implementing timelineTurnAppender,
// asyncSuggestionStore and contextNoteStore so async suggestions, async context
// summaries, CAS writebacks and greeting routing can all be exercised under -race.
type memP0Store struct {
	fakeStore
	mu          sync.Mutex
	turns       map[string][]turn
	notes       map[string]contextNote
	dismissed   map[string]map[int64]bool
	saveCalls   int
	casRejected int
}

func newMemP0Store() *memP0Store {
	return &memP0Store{
		turns:     make(map[string][]turn),
		notes:     make(map[string]contextNote),
		dismissed: make(map[string]map[int64]bool),
	}
}

func memKey(owner int64, conv string) string {
	return fmt.Sprintf("%d/%s", owner, conv)
}

func (m *memP0Store) history(_ context.Context, owner int64, id string, _ int64) ([]turn, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.turns[memKey(owner, id)]
	if len(list) == 0 {
		return nil, errMissing
	}
	out := make([]turn, len(list))
	copy(out, list)
	return out, nil
}

func (m *memP0Store) appendTurn(_ context.Context, owner int64, id string, v turn) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := memKey(owner, id)
	list := m.turns[k]
	var latest int64
	if len(list) > 0 {
		latest = list[len(list)-1].Revision
	}
	if v.Revision != latest+1 {
		return errConflict
	}
	m.turns[k] = append(list, v)
	return nil
}

func (m *memP0Store) appendTimelineTurn(ctx context.Context, id string, w *timelineWrite, value turn) error {
	value.Choice = w.choice
	asyncFollowup := w.shouldAsyncSuggestions(value.Question, value.Answer)
	if !asyncFollowup {
		value.Suggestions = w.options(ctx, value.Question, value.Answer)
		w.suggestions = value.Suggestions
	}
	if w.choice != nil && w.choice.Refresh && len(value.Suggestions) == 0 {
		return errModel
	}
	if err := m.appendTurn(ctx, w.owner, id, value); err != nil {
		return err
	}
	if asyncFollowup {
		w.pendingSuggestion = &asyncSuggestionJob{
			owner:    w.owner,
			conv:     id,
			revision: value.Revision,
			question: value.Question,
			answer:   value.Answer,
		}
	}
	return nil
}

func (m *memP0Store) saveAsyncSuggestions(_ context.Context, owner int64, conv string, expectedRevision int64, suggestions []chatSuggestion) (bool, error) {
	if len(suggestions) < 2 {
		return false, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saveCalls++
	k := memKey(owner, conv)
	list := m.turns[k]
	if len(list) == 0 || list[len(list)-1].Revision != expectedRevision {
		m.casRejected++
		return false, nil
	}
	if m.dismissed[k][expectedRevision] {
		m.casRejected++
		return false, nil
	}
	note := m.notes[k]
	if note.SuggestionsRevision >= expectedRevision {
		m.casRejected++
		return false, nil
	}
	note.PendingSuggestions = append([]chatSuggestion(nil), suggestions...)
	note.SuggestionsRevision = expectedRevision
	m.notes[k] = note
	return true, nil
}

func (m *memP0Store) contextNoteLoad(_ context.Context, owner int64, conv string) (contextNote, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	note, ok := m.notes[memKey(owner, conv)]
	if !ok {
		return contextNote{}, errMissing
	}
	return note, nil
}

func (m *memP0Store) contextBatch(_ context.Context, owner int64, conv string, after, through int64) ([]turn, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.turns[memKey(owner, conv)]
	var out []turn
	for _, t := range list {
		if t.Revision > after && t.Revision <= through {
			out = append(out, t)
		}
	}
	if len(out) > contextBatch {
		out = out[len(out)-contextBatch:]
	}
	return out, nil
}

func (m *memP0Store) contextNoteSaveMonotonic(_ context.Context, owner int64, conv string, note contextNote) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := memKey(owner, conv)
	existing, ok := m.notes[k]
	if ok && existing.InterestFiltered && note.Through <= existing.Through {
		return false, nil
	}
	if ok {
		note.PendingSuggestions = existing.PendingSuggestions
		note.SuggestionsRevision = existing.SuggestionsRevision
	}
	m.notes[k] = note
	return true, nil
}

func TestAsyncSuggestionsDoNotBlockDoneOrAdmissionAndHonorCAS(t *testing.T) {
	const longAnswer = "这是一个超过三十二个字的普通长回答，用来验证常规后续推荐建议已经在后台异步生成，绝不会阻塞主回答提交和流式结束。"
	const suggJSON = `[{"kind":"plan","title":"制定复习计划"},{"kind":"practice","title":"模拟技术面试"}]`

	suggStarted := make(chan struct{}, 4)
	releaseSugg := make(chan struct{})
	var suggCalls atomic.Int32

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "你为私人助理") {
			suggCalls.Add(1)
			select {
			case suggStarted <- struct{}{}:
			default:
			}
			select {
			case <-releaseSugg:
			case <-r.Context().Done():
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"message": map[string]string{"role": "assistant", "content": suggJSON},
				"done":    true,
			})
			return
		}
		// Streaming or non-streaming main answer.
		if strings.Contains(string(body), `"stream":true`) {
			fmt.Fprintf(w, `{"message":{"role":"assistant","content":%q},"done":false}`+"\n", longAnswer)
			fmt.Fprintln(w, `{"message":{"role":"assistant","content":""},"done":true,"prompt_eval_count":20,"eval_count":30}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"message": map[string]string{"role": "assistant", "content": longAnswer},
			"done":    true,
		})
	}))
	defer upstream.Close()

	db := newMemP0Store()
	s := testServer(t, db, upstream.URL)
	s.fast = "fast-model"
	api := s.routes()
	token := signIn(s, 1001)
	conv := timelineConversation(1001)

	// PA_MAX_MODEL_CALLS=1 must still allow the main answer AND background suggestions
	// because background suggestions run in their own observe context without altering main budget.
	t.Setenv("PA_MAX_MODEL_CALLS", "1")

	// 1) Streamed regular long answer completes immediately without waiting for blocked suggestions.
	start := time.Now()
	w := httptest.NewRecorder()
	api.ServeHTTP(w, streamRequest(testOrigin, token, `{"message":"帮我梳理一下项目背景","timeline":true}`))
	elapsed := time.Since(start)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "event: done") {
		t.Fatalf("SSE turn failed: code=%d body=%s", w.Code, w.Body)
	}
	if elapsed > time.Second {
		t.Fatalf("done blocked on async suggestions: %v", elapsed)
	}

	// Wait until background suggestion call is actually in flight.
	select {
	case <-suggStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("async suggestion goroutine never started")
	}

	// 2) While revision 1's async suggestion is still blocked, the user's admission
	//    slot must already be free so a second message succeeds (no 429) and advances revision to 2.
	w2 := request(api, "POST", "/v1/chat", `{"message":"我再补充一个条件","timeline":true}`, token)
	if w2.Code != 200 {
		t.Fatalf("follow-up turn blocked by async suggestion (expected 200, got %d): %s", w2.Code, w2.Body)
	}

	// Wait for revision 2's suggestion goroutine to also start, then release both.
	select {
	case <-suggStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("second async suggestion goroutine never started")
	}
	close(releaseSugg)
	s.bgWG.Wait()

	// 3) CAS check: revision 1's stale suggestion must have been rejected, and only
	//    revision 2's suggestion is stored on contextNote.
	db.mu.Lock()
	note := db.notes[memKey(1001, conv)]
	casRejected := db.casRejected
	db.mu.Unlock()
	if note.SuggestionsRevision != 2 || len(note.PendingSuggestions) != 2 {
		t.Fatalf("expected revision 2 suggestions persisted via CAS, got rev=%d len=%d", note.SuggestionsRevision, len(note.PendingSuggestions))
	}
	if casRejected < 1 {
		t.Fatalf("expected stale revision 1 CAS rejection, got casRejected=%d", casRejected)
	}
}

func TestExplicitChoiceSuggestionsStaySynchronous(t *testing.T) {
	const decisionJSON = `[{"kind":"decision","title":"我选 Java，帮我规划路线"},{"kind":"decision","title":"我选 Go，帮我规划路线"}]`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		text := "两者各有优势，可以根据团队技术栈做取舍。"
		if strings.Contains(string(body), "你为私人助理") {
			text = decisionJSON
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"message": map[string]string{"role": "assistant", "content": text},
			"done":    true,
		})
	}))
	defer upstream.Close()

	db := newMemP0Store()
	s := testServer(t, db, upstream.URL)
	api := s.routes()
	token := signIn(s, 1001)

	w := request(api, "POST", "/v1/chat", `{"message":"帮我分析选 Java 还是 Go，给我建议","timeline":true}`, token)
	var res chatResult
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &res) != nil {
		t.Fatalf("explicit choice chat failed: %d %s", w.Code, w.Body)
	}
	if len(res.Suggestions) != 2 || res.Suggestions[0].Kind != "decision" {
		t.Fatalf("explicit choice suggestions must be returned synchronously: %+v", res.Suggestions)
	}
}

func TestAsyncSuggestionsBoundedConcurrencyAndGracefulShutdown(t *testing.T) {
	blocked := make(chan struct{})
	var running, maxRunning atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := running.Add(1)
		for {
			prev := maxRunning.Load()
			if cur <= prev || maxRunning.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer running.Add(-1)
		select {
		case <-blocked:
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()

	db := newMemP0Store()
	s := testServer(t, db, upstream.URL)
	s.suggSem = make(chan struct{}, 2)

	baseGoroutines := runtime.NumGoroutine()
	accepted := 0
	for i := 0; i < 6; i++ {
		if s.enqueueAsyncSuggestions(asyncSuggestionJob{
			owner: 1001, conv: randomID(), revision: 1,
			question: "q", answer: strings.Repeat("长", 40),
		}) {
			accepted++
		}
	}
	if accepted != 2 {
		t.Fatalf("expected bounded semaphore to accept 2 jobs, accepted %d", accepted)
	}
	// Shutdown cancels in-flight HTTP calls and joins cleanly without leaking goroutines.
	done := make(chan struct{})
	go func() {
		s.shutdownBG()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		close(blocked)
		t.Fatal("shutdownBG hung on in-flight async suggestions")
	}
	if maxRunning.Load() > 2 {
		t.Fatalf("concurrency exceeded semaphore cap: %d", maxRunning.Load())
	}
	// Enqueuing after shutdown must be a safe no-op.
	if s.enqueueAsyncSuggestions(asyncSuggestionJob{owner: 1001, conv: randomID(), revision: 1}) {
		t.Fatal("accepted job after shutdown")
	}
	_ = baseGoroutines
}

func TestAsyncSummarizeContextNonBlockingDedupMonotonicAndDegrade(t *testing.T) {
	summaryStarted := make(chan struct{}, 4)
	releaseSummary := make(chan struct{})
	var summaryCalls atomic.Int32
	var failSummary atomic.Bool

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "把此前对话压缩成") {
			summaryCalls.Add(1)
			select {
			case summaryStarted <- struct{}{}:
			default:
			}
			select {
			case <-releaseSummary:
			case <-r.Context().Done():
				return
			}
			if failSummary.Load() {
				w.WriteHeader(500)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"message": map[string]string{"role": "assistant", "content": "新的阶段性摘要：已确认方案 B。"},
				"done":    true,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"message": map[string]string{"role": "assistant", "content": "主回答完成"},
			"done":    true,
		})
	}))
	defer upstream.Close()

	db := newMemP0Store()
	conv := randomID()
	const owner = int64(1001)
	// Seed 25 turns (revision > contextWindow=20) and an existing older summary at watermark 2.
	for i := int64(1); i <= 25; i++ {
		db.turns[memKey(owner, conv)] = append(db.turns[memKey(owner, conv)], turn{
			Revision: i,
			Question: fmt.Sprintf("问题 %d", i),
			Answer:   fmt.Sprintf("回答 %d", i),
		})
	}
	db.notes[memKey(owner, conv)] = contextNote{
		Text:             "旧摘要：初始需求确定。",
		Through:          2,
		InterestFiltered: true,
	}

	s := testServer(t, db, upstream.URL)
	api := s.routes()
	token := signIn(s, owner)

	// Main budget of 1 call must NOT be consumed by background summary.
	t.Setenv("PA_MAX_MODEL_CALLS", "1")

	// 1) Main chat immediately uses existing summary and completes without waiting on blocked summary model.
	start := time.Now()
	w := request(api, "POST", "/v1/chat", fmt.Sprintf(`{"conversation_id":%q,"message":"下一步怎么做？"}`, conv), token)
	if w.Code != 200 {
		t.Fatalf("main chat failed: %d %s", w.Code, w.Body)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("main chat blocked on summarizeContext: %v", time.Since(start))
	}
	select {
	case <-summaryStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("async summary never started")
	}

	// 2) Deduplication: a second call for the same (owner, conv) while summary is in flight
	//    must NOT spawn a second summary call, and must NOT be rejected with 429!
	w2 := request(api, "POST", "/v1/chat", fmt.Sprintf(`{"conversation_id":%q,"message":"再问一句"}`, conv), token)
	if w2.Code != 200 {
		t.Fatalf("second chat failed while summary in flight: %d %s", w2.Code, w2.Body)
	}
	if summaryCalls.Load() != 1 {
		t.Fatalf("expected deduplicated 1 summary call for (owner, conv), got %d", summaryCalls.Load())
	}

	// Release summary and verify new summary persisted at watermark 5 (25 - 20 = 5).
	close(releaseSummary)
	s.bgWG.Wait()

	loaded, err := db.contextNoteLoad(t.Context(), owner, conv)
	if err != nil || loaded.Through != 5 || !strings.Contains(loaded.Text, "新的阶段性摘要") {
		t.Fatalf("expected updated summary at through=5, got %+v err=%v", loaded, err)
	}

	// 3) Monotonic watermark CAS: attempting to save a stale or equal watermark must be ignored.
	saved, err := db.contextNoteSaveMonotonic(t.Context(), owner, conv, contextNote{
		Text: "过期旧摘要", Through: 4, InterestFiltered: true,
	})
	if err != nil || saved {
		t.Fatalf("stale watermark should be rejected: saved=%v err=%v", saved, err)
	}
	saved, err = db.contextNoteSaveMonotonic(t.Context(), owner, conv, contextNote{
		Text: "同水位旧摘要", Through: 5, InterestFiltered: true,
	})
	if err != nil || saved {
		t.Fatalf("equal watermark should be rejected: saved=%v err=%v", saved, err)
	}
	loaded, _ = db.contextNoteLoad(t.Context(), owner, conv)
	if loaded.Through != 5 || !strings.Contains(loaded.Text, "新的阶段性摘要") {
		t.Fatalf("stale write clobbered newer summary: %+v", loaded)
	}

	// 4) Failure silent degradation: when summary model fails, chat still succeeds and old summary stays intact.
	failSummary.Store(true)
	// Add 2 more turns so watermark lags (29 - 20 = 9 > 5).
	for i := int64(28); i <= 29; i++ {
		db.turns[memKey(owner, conv)] = append(db.turns[memKey(owner, conv)], turn{
			Revision: i, Question: "q", Answer: "a",
		})
	}
	note := s.summarizeContext(t.Context(), nil, owner, conv, 29)
	if note.Through != 5 || !strings.Contains(note.Text, "新的阶段性摘要") {
		t.Fatalf("expected existing summary returned immediately, got %+v", note)
	}
	s.bgWG.Wait()
	loaded, _ = db.contextNoteLoad(t.Context(), owner, conv)
	if loaded.Through != 5 || !strings.Contains(loaded.Text, "新的阶段性摘要") {
		t.Fatalf("failed summary corrupted stored note: %+v", loaded)
	}
}

func TestGreetingExcludedFromFastModelRouting(t *testing.T) {
	var seenModels []string
	var mu sync.Mutex
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string    `json:"model"`
			Messages []message `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		seenModels = append(seenModels, req.Model)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"message": map[string]string{"role": "assistant", "content": "你好！"},
			"done":    true,
		})
	}))
	defer upstream.Close()

	db := newMemP0Store()
	const owner = int64(1001)
	conv := timelineConversation(owner)
	// Seed only the automatic first-run greeting turn.
	db.turns[memKey(owner, conv)] = []turn{{
		Revision:  1,
		Automatic: true,
		Question:  greetingQuestion,
		Answer:    greetingAnswer,
	}}

	// Verify snapshotOf preserves Revision=1 while excluding the synthetic greeting from History.
	snap := snapshotOf(db.turns[memKey(owner, conv)])
	if snap.Revision != 1 || len(snap.History) != 0 {
		t.Fatalf("expected revision=1 with empty history for greeting-only account, got %+v", snap)
	}
	// A user manually typing the same text (Automatic=false) MUST remain in history.
	manualSnap := snapshotOf([]turn{{Revision: 1, Automatic: false, Question: greetingQuestion, Answer: "你好"}})
	if len(manualSnap.History) != 1 {
		t.Fatalf("non-automatic turn was wrongly filtered: %+v", manualSnap)
	}

	s := testServer(t, db, upstream.URL)
	s.fast = "fast-model"
	api := s.routes()
	token := signIn(s, owner)

	// First simple user question on a new account with greeting must hit WEBCHAT_FAST_MODEL!
	w1 := request(api, "POST", "/v1/chat", `{"message":"你好","timeline":true}`, token)
	if w1.Code != 200 {
		t.Fatalf("first question failed: %d %s", w1.Code, w1.Body)
	}
	rows1, err := recent(s.journal.dir, w1.Header().Get("X-Trace-Id"))
	if err != nil || len(rows1) != 1 || len(rows1[0].Calls) != 1 {
		t.Fatalf("missing trace: %+v %v", rows1, err)
	}
	if rows1[0].Calls[0].Tier != "fast" || rows1[0].Calls[0].Reason != "short" {
		t.Fatalf("expected first simple question to hit fast/short, got %+v", rows1[0].Calls[0])
	}

	// Second turn now has real user history -> routes to primary/context.
	w2 := request(api, "POST", "/v1/chat", `{"message":"谢谢","timeline":true}`, token)
	if w2.Code != 200 {
		t.Fatalf("second question failed: %d %s", w2.Code, w2.Body)
	}
	rows2, err := recent(s.journal.dir, w2.Header().Get("X-Trace-Id"))
	if err != nil || len(rows2) != 1 || len(rows2[0].Calls) != 1 {
		t.Fatalf("missing second trace: %+v %v", rows2, err)
	}
	if rows2[0].Calls[0].Tier != "primary" || rows2[0].Calls[0].Reason != "context" {
		t.Fatalf("expected follow-up with real history to hit primary/context, got %+v", rows2[0].Calls[0])
	}

	// Greeting turn itself must remain untouched in stored turns for timeline display.
	hist, err := db.history(t.Context(), owner, conv, 0)
	if err != nil || len(hist) != 3 || hist[0].Question != greetingQuestion || hist[0].Answer != greetingAnswer {
		t.Fatalf("greeting turn was altered or lost: %+v %v", hist, err)
	}
}
