package wechat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"personal-agent/internal/chat"
	"personal-agent/internal/cli"
	"personal-agent/internal/planner"
	"personal-agent/internal/postgres"
)

// Telegram is a second channel on the same assistant core: identical
// commands, cloud worker, state and schedules, only the transport differs.
// The bot token never enters persisted state; it comes from
// TELEGRAM_BOT_TOKEN or <config>/telegram.token. The owner chat binds on the
// first private /start (or TELEGRAM_CHAT_ID) and is stored in state.TG.

var errTGAuth = errors.New("Telegram bot token 失效或未授权，请检查配置")

// tgRateLimit carries Telegram's retry_after so the delivery loop can wait
// exactly as long as the API asked instead of guessing.
type tgRateLimit struct{ After time.Duration }

func (e *tgRateLimit) Error() string { return "Telegram 限流" }

type tgIdentity struct {
	ChatID string `json:",omitempty"`
	Offset int64  `json:",omitempty"`
}

type tgRuntime struct {
	token       string
	api         string
	client      *http.Client
	pollTimeout time.Duration
	mu          chan struct{}
	next        time.Time
}

type tgChat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}
type tgMessage struct {
	MessageID int64  `json:"message_id"`
	Date      int64  `json:"date"`
	Chat      tgChat `json:"chat"`
	Text      string `json:"text"`
}
type tgUpdate struct {
	UpdateID int64      `json:"update_id"`
	Message  *tgMessage `json:"message"`
}
type tgMe struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}
type tgReply struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	ErrorCode   int             `json:"error_code"`
	Description string          `json:"description"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

const tgPollTimeout = 25 * time.Second

// call posts one Bot API method and returns the raw result payload.
func (t *tgRuntime) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	body, e := json.Marshal(params)
	if e != nil {
		return nil, e
	}
	req, e := http.NewRequestWithContext(ctx, "POST", t.api+"/bot"+t.token+"/"+method, bytes.NewReader(body))
	if e != nil {
		return nil, e
	}
	req.Header.Set("Content-Type", "application/json")
	resp, e := t.client.Do(req)
	if e != nil {
		return nil, fmt.Errorf("Telegram 网络请求失败: %w", e)
	}
	defer resp.Body.Close()
	var r tgReply
	if json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&r) != nil {
		return nil, errors.New("Telegram 响应格式异常")
	}
	if !r.OK {
		switch {
		case r.ErrorCode == 401 || r.ErrorCode == 404:
			return nil, errTGAuth
		case r.ErrorCode == 429:
			return nil, &tgRateLimit{After: time.Duration(max(1, r.Parameters.RetryAfter)) * time.Second}
		default:
			return nil, fmt.Errorf("Telegram %s 失败 %d：%s", method, r.ErrorCode, r.Description)
		}
	}
	return r.Result, nil
}

func (t *tgRuntime) getMe(ctx context.Context) (tgMe, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	raw, e := t.call(ctx, "getMe", map[string]any{})
	if e != nil {
		return tgMe{}, e
	}
	var me tgMe
	return me, json.Unmarshal(raw, &me)
}

func (t *tgRuntime) getUpdates(ctx context.Context, offset int64) ([]tgUpdate, error) {
	timeout := t.pollTimeout
	if timeout <= 0 {
		timeout = tgPollTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout+15*time.Second)
	defer cancel()
	raw, e := t.call(ctx, "getUpdates", map[string]any{"offset": offset, "timeout": int(timeout / time.Second), "allowed_updates": []string{"message"}})
	if e != nil {
		return nil, e
	}
	var out []tgUpdate
	return out, json.Unmarshal(raw, &out)
}

// send reserves the next one-message-per-second slot without blocking the
// event loop: when the slot is not free yet it returns tgRateLimit, which the
// delivery loop already knows how to defer.
func (t *tgRuntime) send(ctx context.Context, chatID, text string) error {
	if chatID == "" {
		return errors.New("Telegram 尚未绑定聊天")
	}
	select {
	case t.mu <- struct{}{}:
		defer func() { <-t.mu }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if wait := time.Until(t.next); wait > 0 {
		return &tgRateLimit{After: wait}
	}
	t.next = time.Now().Add(1100 * time.Millisecond)
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	_, e := t.call(ctx, "sendMessage", map[string]any{"chat_id": chatID, "text": text, "disable_web_page_preview": true})
	return e
}

// draft pushes one ephemeral preview frame. The draft is never persisted;
// the regular outbox still delivers the final sendMessage.
func (t *tgRuntime) draft(ctx context.Context, chatID, id int64, text string) error {
	_, e := t.call(ctx, "sendMessageDraft", map[string]any{"chat_id": chatID, "draft_id": id, "text": text})
	return e
}

// tgDraft mirrors streamed answer fragments into Telegram's draft preview.
// Model deltas arrive on the worker goroutine through push; a single flusher
// paces sendMessageDraft calls to roughly two per second. Nothing is sent
// until the first delta, so commands without model output never flash a
// placeholder. stop performs a last flush before the final message persists.
type tgDraft struct {
	rt     *tgRuntime
	chatID int64
	id     int64
	every  time.Duration
	ctx    context.Context

	mu   sync.Mutex
	buf  strings.Builder
	sent string
	dead bool

	startOnce sync.Once
	stopOnce  sync.Once
	begin     chan struct{}
	halt      chan struct{}
	done      chan struct{}
}

func newTGDraft(ctx context.Context, rt *tgRuntime, chatID int64) *tgDraft {
	d := &tgDraft{rt: rt, chatID: chatID, id: time.Now().UnixMicro(), every: 600 * time.Millisecond, ctx: ctx, begin: make(chan struct{}), halt: make(chan struct{}), done: make(chan struct{})}
	go d.run()
	return d
}

func (d *tgDraft) push(s string) {
	d.mu.Lock()
	d.buf.WriteString(s)
	d.mu.Unlock()
	d.startOnce.Do(func() { close(d.begin) })
}

func (d *tgDraft) run() {
	defer close(d.done)
	select {
	case <-d.begin:
	case <-d.halt:
		return
	}
	select {
	case <-d.halt:
		return
	default:
	}
	every := d.every
	if every <= 0 {
		every = 600 * time.Millisecond
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		if !d.flush() {
			return
		}
		select {
		case <-d.halt:
			d.flush()
			return
		case <-tick.C:
		}
	}
}

// flush reports false when the draft channel is gone for good: an auth or
// unknown-method answer means this Bot API cannot serve drafts at all, so
// retrying every tick would only spam the log for the rest of the reply.
func (d *tgDraft) flush() bool {
	d.mu.Lock()
	if d.dead {
		d.mu.Unlock()
		return false
	}
	raw := d.buf.String()
	d.mu.Unlock()
	// sendMessageDraft accepts at most 4096 characters per frame.
	r := []rune(raw)
	if len(r) > 4096 {
		r = r[:4096]
	}
	text := string(r)
	d.mu.Lock()
	unchanged := text == d.sent
	d.mu.Unlock()
	if unchanged {
		return true
	}
	cctx, cancel := context.WithTimeout(d.ctx, 10*time.Second)
	err := d.rt.draft(cctx, d.chatID, d.id, text)
	cancel()
	if err != nil {
		if errors.Is(err, errTGAuth) {
			d.mu.Lock()
			d.dead = true
			d.mu.Unlock()
			return false
		}
		fmt.Fprintln(os.Stderr, "Telegram 草稿更新失败", err)
		return true
	}
	d.mu.Lock()
	d.sent = text
	d.mu.Unlock()
	return true
}

func (d *tgDraft) stop() {
	d.stopOnce.Do(func() { close(d.halt) })
	<-d.done
}

func tgToken(dir string) (string, error) {
	if token := strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN")); token != "" {
		return token, nil
	}
	raw, e := os.ReadFile(filepath.Join(dir, "telegram.token"))
	if e != nil {
		return "", errors.New("缺少 Telegram bot token：设置 TELEGRAM_BOT_TOKEN 或在配置目录放 telegram.token（@BotFather 创建）")
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", errors.New("telegram.token 为空")
	}
	return token, nil
}

// RunTelegram mirrors wechat.Run: persistent state, optional cloud worker,
// and the same command surface through acceptInbound.
func RunTelegram(ctx context.Context, dir string, app *cli.App) error {
	if app == nil || app.Session.Store == nil {
		return errors.New("telegram serve 需要持久模式（PostgreSQL 会话）")
	}
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	lock, e := os.OpenFile(filepath.Join(dir, "telegram.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return e
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return errors.New("已有 Telegram 进程，请先停止")
	}
	b := bot{app: app, qualityEnabled: true, file: filepath.Join(dir, "telegram.json")}
	b.tg = &tgRuntime{api: "https://api.telegram.org", client: &http.Client{Timeout: 45 * time.Second}, mu: make(chan struct{}, 1)}
	b.ch = tgChannel{b: &b}
	raw, e := os.ReadFile(b.file)
	if e == nil {
		if json.Unmarshal(raw, &b.state) != nil {
			return errors.New("Telegram 状态文件损坏")
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	if b.TG == nil {
		b.TG = &tgIdentity{}
	}
	token, e := tgToken(dir)
	if e != nil {
		return e
	}
	b.tg.token = token
	me, e := b.tg.getMe(ctx)
	if e != nil {
		return e
	}
	if chat := strings.TrimSpace(os.Getenv("TELEGRAM_CHAT_ID")); chat != "" {
		b.TG.ChatID = chat
	}
	app.Session.ID = fmt.Sprintf("telegram-%x", sha256.Sum256([]byte(strconv.FormatInt(me.ID, 10))))
	if app.Project != "" {
		b.setProject(app.Project)
	}
	fmt.Println("Telegram 个人助手已启动，仅处理绑定私聊。Ctrl+C 停止。")
	mode := os.Getenv("PA_CLOUD")
	if mode == "check" || mode == "serve" {
		return b.startCloud(ctx, dir, app.Session.Store.(*postgres.Store), mode == "check")
	}
	if e := b.startLearning(ctx, app.Session.Store.(*postgres.Store)); e != nil {
		return e
	}
	if app.Project != "" && b.Project != app.Project {
		b.setProject(app.Project)
		if e := b.save(); e != nil {
			return e
		}
	}
	return b.transport().serve(ctx)
}

func (b *bot) tgOffset() int64 {
	if b.TG == nil {
		return 0
	}
	return b.TG.Offset
}

func (b *bot) acceptTG(ctx context.Context, u tgUpdate, now time.Time) error {
	return b.acceptInbound(ctx, incoming{
		ID:        strconv.FormatInt(u.UpdateID, 10),
		Text:      strings.TrimSpace(u.Message.Text),
		CreatedMS: u.Message.Date * 1000,
	}, now)
}

// handleTGUpdate binds the first private /start, drops everything not from
// the bound owner, and advances the persisted update offset.
func (b *bot) handleTGUpdate(ctx context.Context, u tgUpdate) error {
	msg := u.Message
	if msg == nil {
		return nil
	}
	if b.TG == nil {
		b.TG = &tgIdentity{}
	}
	chatID := strconv.FormatInt(msg.Chat.ID, 10)
	text := strings.TrimSpace(msg.Text)
	if b.TG.ChatID == "" {
		if msg.Chat.Type == "private" && text == "/start" {
			b.TG.ChatID = chatID
			// Queue the greeting so pacing and retries share the outbox path.
			b.queue("已绑定 Telegram 个人助手。发送 /help 查看命令。", "")
			return b.save()
		}
		return nil
	}
	if msg.Chat.Type != "private" || chatID != b.TG.ChatID || text == "" {
		return nil
	}
	return b.acceptTG(ctx, u, time.Now())
}

type tgPoll struct {
	updates []tgUpdate
}

// serveTG mirrors serve: one event loop owns all state; the poll, the cloud
// worker and the reminder clock never block each other.
func (b *bot) serveTG(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopGoogle, err := b.startGoogle(ctx)
	if err != nil {
		return err
	}
	defer func() {
		cancel()
		if b.googleWorker.busy {
			<-b.googleWorker.done
		}
		stopGoogle()
	}()
	results := make(chan tgPoll, 1)
	failures := make(chan error, 1)
	poll := func(offset int64) {
		go func() {
			list, e := b.tg.getUpdates(ctx, offset)
			if e != nil {
				failures <- e
			} else {
				results <- tgPoll{list}
			}
		}()
	}
	poll(b.tgOffset())
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var messages <-chan amqp.Delivery
	var finished <-chan response
	var health <-chan time.Time
	if b.cloud != nil {
		timer := time.NewTicker(15 * time.Second)
		defer timer.Stop()
		health = timer.C
		messages = b.cloud.stream
		finished = b.cloud.done
		defer func() {
			cancel()
			if b.cloud.busy {
				<-finished
			}
		}()
	}
	lastPoll := time.Now()
	archived := make(chan receipt, 1)
	writing := false
	auditResults := make(chan string, 1)
	auditing := false
	var nextAudit time.Time
	defer func() {
		cancel()
		if auditing {
			<-auditResults
		}
	}()
	var retry <-chan time.Time
	delay := time.Second
	flows := newFlowWorkers()
	for {
		select {
		case <-ctx.Done():
			return nil
		case reply := <-b.googleWorker.done:
			if err := b.googleFinish(ctx, reply); err != nil {
				return err
			}
		case reply := <-flows.done:
			flows.stop(reply.claim)
			if err := b.finishWorkflow(ctx, reply, time.Now()); err != nil {
				return err
			}
		case r := <-b.cronDone:
			b.cronFinish(r)
			if e := b.save(); e != nil {
				return e
			}
		case result := <-auditResults:
			auditing = false
			now := time.Now()
			if result == "" {
				nextAudit = now.Add(time.Hour)
				break
			}
			b.Digest.Audit, b.Digest.AuditAt = result, now
			if e := b.save(); e != nil {
				return e
			}
		case result := <-archived:
			writing = false
			b.completeArchive(result, time.Now())
			if e := b.save(); e != nil {
				return e
			}
		case <-health:
			if time.Since(lastPoll) > 3*time.Minute {
				return errors.New("Telegram 轮询连续失败")
			}
			if e := b.cloud.health(ctx); e != nil {
				return e
			}
			notify("WATCHDOG=1")
		case msg, ok := <-messages:
			if !ok {
				return errors.New("RabbitMQ 消费中断")
			}
			if e := b.dispatch(ctx, msg); e != nil {
				return e
			}
		case r := <-finished:
			if e := b.finish(r); e != nil {
				return e
			}
		case e := <-failures:
			if errors.Is(e, errTGAuth) {
				return e
			}
			fmt.Fprintln(os.Stderr, "Telegram 轮询失败，将重试", e)
			retry = time.After(delay)
			delay = min(delay*2, time.Minute)
		case <-retry:
			poll(b.tgOffset())
			retry = nil
		case res := <-results:
			lastPoll = time.Now()
			notify("READY=1")
			delay = time.Second
			before := b.tgOffset()
			for _, u := range res.updates {
				if e := b.transport().acceptUpdate(ctx, u); e != nil {
					return e
				}
			}
			// Like the WeChat cursor, the update watermark advances only
			// after the whole batch succeeded; a mid-batch failure refetches
			// and Seen deduplicates the replay.
			if n := len(res.updates); n > 0 && b.TG != nil {
				b.TG.Offset = res.updates[n-1].UpdateID + 1
			}
			if b.tgOffset() != before {
				if e := b.save(); e != nil {
					return e
				}
			}
			retry = time.After(300 * time.Millisecond)
		case <-tick.C:
		}
		now := time.Now()
		if b.cloud != nil && !auditing && !now.Before(nextAudit) && now.Sub(b.Digest.AuditAt) >= 7*24*time.Hour {
			auditing = true
			go func() {
				result, e := b.cloud.db.MemoryAudit(ctx)
				if e != nil {
					result = ""
				}
				auditResults <- result
			}()
		}
		b.googleNext(ctx, now)
		qualityChecked := b.sweepDataOps(ctx, now)
		changed := b.due(now)
		cronChanged := b.cronDue(ctx, now)
		expiredTools := b.Actions.Expire(now)
		if b.digestDue(now) || changed || cronChanged || qualityChecked || expiredTools {
			if e := b.save(); e != nil {
				return e
			}
		}
		if err := flows.advance(ctx, b, now); err != nil {
			return err
		}
		if !writing {
			if doc, ok := b.nextArchive(now); ok {
				writing = true
				model := b.app.Session.Model
				go func() {
					var err error
					if remote, ok := model.(chat.Bridge); ok {
						err = planner.Deliver(ctx, remote, doc)
					} else {
						home, e := os.UserHomeDir()
						if e != nil {
							err = e
						} else {
							err = planner.Save(filepath.Join(home, "wiki"), doc)
						}
					}
					archived <- receipt{doc.ID, err}
				}()
			}
		}
		if e := b.flush(ctx, now); e != nil {
			if ctx.Err() != nil {
				return nil
			}
			return e
		}
	}
}
