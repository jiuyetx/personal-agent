package wechat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/cli"
	"personal-agent/internal/knowledge"
)

func fixture(t *testing.T) *bot {
	b := &bot{file: filepath.Join(t.TempDir(), "state.json"), app: &cli.App{Index: knowledge.Index{File: "../../testdata/sample.ndjson"}, Limit: 3}}
	b.Account = account{Owner: "me", Bot: "bot", Token: "dummy"}
	return b
}
func inbound(t *testing.T) message {
	var m message
	if e := json.Unmarshal([]byte(`{"message_id":18446744073709551614,"message_type":1,"from_user_id":"me","to_user_id":"bot","context_token":"ctx","item_list":[{"type":1,"text_item":{"text":"/search 茶会"}}]}`), &m); e != nil {
		t.Fatal(e)
	}
	return m
}
func restart(t *testing.T, b *bot) *bot {
	f, e := os.Stat(b.file)
	if e != nil || f.Mode().Perm() != 0600 {
		t.Fatal(e)
	}
	data, e := os.ReadFile(b.file)
	if e != nil {
		t.Fatal(e)
	}
	c := &bot{file: b.file, app: b.app}
	if e = json.Unmarshal(data, &c.state); e != nil {
		t.Fatal(e)
	}
	return c
}
func TestOwnerAndReplay(t *testing.T) {
	b := fixture(t)
	for _, change := range []func(*message){
		func(m *message) { m.From = "unknown" }, func(m *message) { m.Group = "room" }, func(m *message) { m.To = "other" }, func(m *message) { m.Kind = 2 }, func(m *message) { m.Items[0].Type = 3 },
	} {
		m := inbound(t)
		change(&m)
		if e := b.accept(t.Context(), m); e != nil || len(b.Seen) > 0 {
			t.Fatal(e)
		}
	}
	m := inbound(t)
	if e := b.accept(t.Context(), m); e != nil {
		t.Fatal(e)
	}
	b = restart(t, b)
	m.ID = json.RawMessage(`"18446744073709551614"`)
	if e := b.accept(t.Context(), m); e != nil || len(b.Pending) != 1 || !strings.Contains(b.Pending[0].Text, "茶会") {
		t.Fatal(e, b.Pending)
	}
	if !strings.Contains(b.handle(t.Context(), "/forget 1", time.Now()), "不支持") {
		t.Fatal("remote forget")
	}
}
func TestSchedule(t *testing.T) {
	b := fixture(t)
	now := time.Date(2026, 12, 22, 8, 29, 0, 0, china)
	b.toolCommand("/daily 08:30 阅读 Go", now)
	b.toolCommand("/remind 1m 吃饭", now)
	if b.due(now) || !b.due(now.Add(49*time.Hour)) || len(b.Pending) != 2 || len(b.Tasks) != 1 {
		t.Fatal(b.Tasks)
	}
	if e := b.save(); e != nil {
		t.Fatal(e)
	}
	b = restart(t, b)
	if b.due(now.Add(49*time.Hour)) || b.Tasks[0].At.Day() != 25 {
		t.Fatal(b.Tasks)
	}
	b.toolCommand("/cancel 1", now)
	if len(b.Tasks) != 0 {
		t.Fatal("cancel")
	}
}
func TestRetry(t *testing.T) {
	b := fixture(t)
	b.queue("验证", "ctx")
	id := b.Pending[0].ID
	calls := make(chan string, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Msg message }
		if r.URL.Path != "/ilink/bot/sendmessage" || r.Header.Get("Authorization") != "Bearer dummy" || json.NewDecoder(r.Body).Decode(&body) != nil || body.Msg.To != "me" || body.Msg.Token != "ctx" {
			t.Error("bad request")
		}
		calls <- body.Msg.Client
		if len(calls) == 1 {
			w.WriteHeader(503)
			return
		}
		fmt.Fprint(w, `{"ret":0}`)
	}))
	defer srv.Close()
	b.Account.Base = srv.URL
	now := time.Now()
	if e := b.flush(t.Context(), now); e != nil || len(b.Pending) != 1 {
		t.Fatal(e)
	}
	b = restart(t, b)
	if e := b.flush(t.Context(), now.Add(time.Minute)); e != nil || len(b.Pending) != 0 || len(calls) != 2 || <-calls != id || <-calls != id {
		t.Fatal(e)
	}
}

type fakeModel struct{}

func (fakeModel) Complete(_ context.Context, r chat.Request) (string, error) {
	return fmt.Sprintf("%s/%d", r.Question, len(r.History)), nil
}
func TestConversation(t *testing.T) {
	b := fixture(t)
	b.app.Session.Model = fakeModel{}
	for i := 0; i < 2; i++ {
		if s := b.handle(t.Context(), "你好", time.Now()); strings.TrimSpace(s) != fmt.Sprintf("你好/%d", i) {
			t.Fatal(s)
		}
	}
	for _, url := range []string{"https://weixin.qq.com.example.org", "http://ilinkai.weixin.qq.com", "https://x@ilinkai.weixin.qq.com"} {
		if trusted(url) {
			t.Fatal(url)
		}
	}
}
func TestChineseReminders(t *testing.T) {
	now := time.Date(2026, 12, 31, 18, 0, 0, 0, china)
	for line, want := range map[string]string{
		"明天上午九点提醒我准备面试": "/remind 15h0m0s 准备面试",
		"每天下午三点半提醒我喝水":  "/daily 15:30 喝水",
		"半小时后提醒我走走":     "/remind 30m0s 走走",
		"请十分钟后提醒我阅读":    "/remind 10m0s 阅读",
		"后天08:05提醒我打卡":  "/remind 38h5m0s 打卡",
	} {
		if got, ok := natural(line, now); !ok || got != want {
			t.Fatalf("%s => %s", line, got)
		}
	}
	if _, ok := natural("你能提醒我吗", now); ok {
		t.Error("false positive")
	}
}

func TestAgentReminderTools(t *testing.T) {
	b := fixture(t)
	m := inbound(t)
	for i, q := range []string{"/agent 明天上午九点提醒我准备面试", "/agent 查看提醒", "/agent 取消提醒 #1"} {
		m.ID = json.RawMessage(fmt.Sprint(i + 101))
		m.Items[0].Text.Text = q
		if e := b.accept(t.Context(), m); e != nil {
			t.Fatal(e)
		}
		b = restart(t, b)
		if len(b.Pending) != i+1 {
			t.Fatal("missing reply")
		}
		if i < 2 && (len(b.Tasks) != 1 || !strings.Contains(b.Pending[i].Text, "准备面试")) {
			t.Fatal(b.Tasks, b.Pending)
		}
		if i == 2 && (len(b.Tasks) != 0 || !strings.Contains(b.Pending[i].Text, "已取消")) {
			t.Fatal("cancel")
		}
	}
	for _, q := range []string{"/agent 不要取消提醒 1", "/agent 查笔记 取消提醒 1", "/agent 取消提醒 1 和 2", "/agent /cancel 1"} {
		if _, ok := reminderTool(q, time.Now()); ok {
			t.Fatal("ambiguous write", q)
		}
	}
}

func TestWeChatPollReplayAndWatermark(t *testing.T) {
	b := fixture(t)
	b.qualityEnabled = true
	now := time.Now().UTC()
	batch := result{Cursor: "first", Messages: []message{inbound(t)}}
	if err := b.applyWeChat(t.Context(), batch, now); err != nil {
		t.Fatal(err)
	}
	b = restart(t, b)
	b.qualityEnabled = true
	if b.Cursor != "first" || !b.LearningPollAt.Equal(now) || len(b.Pending) == 0 {
		t.Fatal("missing persisted poll batch")
	}
	pending := len(b.Pending)
	if err := b.applyWeChat(t.Context(), batch, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(b.Pending) != pending || !b.LearningPollAt.Equal(now) {
		t.Fatal("replayed delivery or advanced watermark too early")
	}
	if err := b.applyWeChat(t.Context(), result{}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if b = restart(t, b); b.Cursor != "first" || !b.LearningPollAt.Equal(now.Add(time.Minute)) {
		t.Fatal("idle watermark did not advance independently of cursor")
	}
}
