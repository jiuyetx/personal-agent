package wechat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func tgFixture(t *testing.T, srv *httptest.Server) *bot {
	b := fixture(t)
	b.tg = &tgRuntime{api: srv.URL, token: "t", client: srv.Client(), mu: make(chan struct{}, 1)}
	b.TG = &tgIdentity{}
	return b
}

func tgTestUpdate(id int64, chatType, chatID, text string) tgUpdate {
	return tgUpdate{UpdateID: id, Message: &tgMessage{
		MessageID: id * 10, Date: 1766000000,
		Chat: tgChat{ID: mustInt(chatID), Type: chatType},
		Text: text,
	}}
}

func mustInt(s string) int64 {
	var n int64
	fmt.Sscan(s, &n)
	return n
}

func TestTGBindingAndOwnerFilter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"result":{}}`)
	}))
	defer srv.Close()
	b := tgFixture(t, srv)
	ctx := t.Context()
	// Unbound: only private /start binds; other chats and commands are ignored.
	if e := b.handleTGUpdate(ctx, tgTestUpdate(1, "group", "42", "/start")); e != nil || b.TG.ChatID != "" {
		t.Fatal("group bound", e)
	}
	if e := b.handleTGUpdate(ctx, tgTestUpdate(2, "private", "42", "/help")); e != nil || b.TG.ChatID != "" {
		t.Fatal("unbound command processed", e)
	}
	if e := b.handleTGUpdate(ctx, tgTestUpdate(3, "private", "42", "/start")); e != nil || b.TG.ChatID != "42" {
		t.Fatal("bind failed", e, b.TG)
	}
	// Bound: only the owner private chat passes commands through.
	if e := b.handleTGUpdate(ctx, tgTestUpdate(4, "private", "43", "/help")); e != nil {
		t.Fatal(e)
	}
	if e := b.handleTGUpdate(ctx, tgTestUpdate(5, "private", "42", "/reminders")); e != nil {
		t.Fatal(e)
	}
	if len(b.Pending) != 2 || b.TG.Offset != 0 {
		t.Fatal(b.Pending, b.TG)
	}
	// The watermark advances per batch in serveTG; emulate it, then verify
	// binding and offset survive restart.
	b.TG.Offset = 6
	if e := b.save(); e != nil {
		t.Fatal(e)
	}
	b = restart(t, b)
	if b.TG.ChatID != "42" || b.TG.Offset != 6 {
		t.Fatal("state lost", b.TG)
	}
}

func TestTGSendAndRetry(t *testing.T) {
	var mu sync.Mutex
	var sent []string
	fail := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/sendMessage") {
			t.Errorf("unexpected call %s", r.URL.Path)
		}
		var p struct {
			ChatID string `json:"chat_id"`
			Text   string `json:"text"`
		}
		json.NewDecoder(r.Body).Decode(&p)
		mu.Lock()
		sent = append(sent, p.ChatID+":"+p.Text)
		first := fail
		fail = false
		mu.Unlock()
		if first {
			w.WriteHeader(500)
			fmt.Fprint(w, `{"ok":false,"error_code":500,"description":"boom"}`)
			return
		}
		fmt.Fprint(w, `{"ok":true,"result":{}}`)
	}))
	defer srv.Close()
	b := tgFixture(t, srv)
	b.TG.ChatID = "42"
	b.queue("你好", "")
	now := time.Now()
	if e := b.flush(t.Context(), now); e != nil || len(b.Pending) != 1 {
		t.Fatal(e, b.Pending)
	}
	b.tg.next = time.Time{} // pace slots use the real clock; the test jumps ahead
	if e := b.flush(t.Context(), now.Add(time.Minute)); e != nil || len(b.Pending) != 0 {
		t.Fatal(e, b.Pending)
	}
	if len(sent) != 2 || sent[0] != "42:你好" {
		t.Fatal(sent)
	}
}

func TestTGRateLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":false,"error_code":429,"description":"too many","parameters":{"retry_after":7}}`)
	}))
	defer srv.Close()
	b := tgFixture(t, srv)
	b.TG.ChatID = "42"
	b.queue("hi", "")
	now := time.Now()
	if e := b.flush(t.Context(), now); e != nil || len(b.Pending) != 1 {
		t.Fatal(e)
	}
	if d := b.Pending[0]; !d.Next.After(now.Add(5 * time.Second)) {
		t.Fatal("retry_after ignored", d.Next)
	}
}

func TestTGAuthError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":false,"error_code":401,"description":"unauthorized"}`)
	}))
	defer srv.Close()
	b := tgFixture(t, srv)
	b.TG.ChatID = "42"
	b.queue("hi", "")
	if e := b.flush(t.Context(), time.Now()); e == nil {
		t.Fatal("auth error swallowed")
	}
}

func TestTGDraftStreamsAndStops(t *testing.T) {
	var mu sync.Mutex
	var drafts []string
	var ids map[int64]bool
	ids = map[int64]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/sendMessageDraft") {
			t.Errorf("unexpected call %s", r.URL.Path)
		}
		var p struct {
			ChatID  int64  `json:"chat_id"`
			DraftID int64  `json:"draft_id"`
			Text    string `json:"text"`
		}
		json.NewDecoder(r.Body).Decode(&p)
		mu.Lock()
		ids[p.DraftID] = true
		drafts = append(drafts, p.Text)
		mu.Unlock()
		fmt.Fprint(w, `{"ok":true,"result":true}`)
	}))
	defer srv.Close()
	b := tgFixture(t, srv)
	d := newTGDraft(t.Context(), b.tg, 42)
	d.every = 15 * time.Millisecond
	// No model output: stop before the first delta must not send anything.
	idle := newTGDraft(t.Context(), b.tg, 43)
	idle.every = 15 * time.Millisecond
	idle.stop()
	// Pushed fragments flush on the ticker; the last frame carries everything.
	d.push("你")
	d.push("好")
	d.push("，世界")
	time.Sleep(80 * time.Millisecond)
	d.push("！")
	d.stop()
	mu.Lock()
	defer mu.Unlock()
	if len(ids) != 1 {
		t.Fatal("draft id changed", ids)
	}
	if len(drafts) == 0 || drafts[len(drafts)-1] != "你好，世界！" {
		t.Fatal(drafts)
	}
	for i := 1; i < len(drafts); i++ {
		if !strings.HasPrefix(drafts[i], drafts[i-1]) {
			t.Fatal("draft text must grow", drafts)
		}
	}
}

// TestTGServe runs the real poll loop against a scripted Bot API: bind on
// /start, route a command through the shared pipeline, persist the offset.
func TestTGServe(t *testing.T) {
	var mu sync.Mutex
	var pollOffsets []int64
	var sent []string
	batch := `[{"update_id":1,"message":{"message_id":11,"date":1766000000,"chat":{"id":42,"type":"private"},"text":"/start"}},` +
		`{"update_id":2,"message":{"message_id":12,"date":1766000000,"chat":{"id":42,"type":"group"},"text":"/start"}},` +
		`{"update_id":3,"message":{"message_id":13,"date":1766000000,"chat":{"id":42,"type":"private"},"text":"/reminders"}}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			var p struct {
				Offset int64 `json:"offset"`
			}
			json.NewDecoder(r.Body).Decode(&p)
			pollOffsets = append(pollOffsets, p.Offset)
			if len(pollOffsets) == 1 {
				fmt.Fprintf(w, `{"ok":true,"result":%s}`, batch)
			} else {
				fmt.Fprint(w, `{"ok":true,"result":[]}`)
			}
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			var p struct {
				ChatID string `json:"chat_id"`
				Text   string `json:"text"`
			}
			json.NewDecoder(r.Body).Decode(&p)
			sent = append(sent, p.ChatID+":"+p.Text)
			fmt.Fprint(w, `{"ok":true,"result":{}}`)
		default:
			t.Errorf("unexpected call %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	b := tgFixture(t, srv)
	b.tg.pollTimeout = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- b.serveTG(ctx) }()
	deadline := time.Now().Add(8 * time.Second)
	for {
		mu.Lock()
		ready := len(sent) >= 2 && len(pollOffsets) >= 2
		mu.Unlock()
		if ready || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 2 || sent[0] != "42:已绑定 Telegram 个人助手。发送 /help 查看命令。" || !strings.Contains(sent[1], "42:") {
		t.Fatal(sent)
	}
	if len(pollOffsets) < 2 || pollOffsets[1] != 4 {
		t.Fatal("unexpected poll offsets", pollOffsets)
	}
	data, e := os.ReadFile(b.file)
	if e != nil {
		t.Fatal(e)
	}
	var s state
	if json.Unmarshal(data, &s) != nil || s.TG == nil || s.TG.ChatID != "42" || s.TG.Offset != 4 {
		t.Fatal("state", string(data))
	}
}
