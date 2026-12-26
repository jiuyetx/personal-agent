package wechat

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/redis/go-redis/v9"
	"personal-agent/internal/budget"
	"personal-agent/internal/chat"
	"personal-agent/internal/cli"
	"personal-agent/internal/observe"
	"personal-agent/internal/planner"
	"personal-agent/internal/postgres"
	"personal-agent/internal/semantic"
)

type cloudConfig struct{ Redis, Rabbit, Broker, URL string }
type job struct {
	Trace                    *observe.Record `json:",omitempty"`
	CoachEpoch               uint64          `json:",omitempty"`
	ID, Line, Project, Token string
	Created                  time.Time
}
type response struct {
	traceCtx context.Context
	started  time.Time
	plan     *planner.Run
	msg      amqp.Delivery
	answer   string
	review   *reviewCitationGuard
	proposal *coachProposal
	draft    *tgDraft
}
type cloud struct {
	db     *postgres.Store
	cache  *redis.Client
	conn   *amqp.Connection
	ch     *amqp.Channel
	stream <-chan amqp.Delivery
	done   chan response
	busy   bool
	lease  string
	queue  string
	lock   string
}

const queueName = "pa_chat"
const tgQueueName = "pa_tg_chat"
const lockKey = "pa:wx:leader"
const tgLockKey = "pa:tg:leader"

func (c *cloud) close() {
	if c.conn != nil {
		c.conn.Close()
	}
	if c.cache != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		c.cache.Eval(ctx, "if redis.call('get',KEYS[1])==ARGV[1] then return redis.call('del',KEYS[1]) end", []string{c.lock}, c.lease)
		c.cache.Close()
	}
}
func ConfigureEmbedding(dir string, db *postgres.Store) error {
	var cfg cloudConfig
	data, e := os.ReadFile(filepath.Join(dir, "cloud.json"))
	if e != nil || json.Unmarshal(data, &cfg) != nil || cfg.URL == "" {
		return errors.New("云配置无效")
	}
	key, e := os.ReadFile(filepath.Join(dir, "bridge.key"))
	if e != nil {
		return e
	}
	db.Embed = semantic.Client{URL: cfg.URL, Key: strings.TrimSpace(string(key))}
	return nil
}
func connect(ctx context.Context, dir string, app *cli.App, db *postgres.Store, queue, lock string) (*cloud, error) {
	var cfg cloudConfig
	data, e := os.ReadFile(filepath.Join(dir, "cloud.json"))
	if e != nil || json.Unmarshal(data, &cfg) != nil || cfg.Redis == "" || cfg.Rabbit == "" {
		return nil, errors.New("云配置无效")
	}
	key, e := os.ReadFile(filepath.Join(dir, "bridge.key"))
	if e != nil || len(strings.TrimSpace(string(key))) < 40 {
		return nil, errors.New("缺少本地模型网关密钥")
	}
	c := &cloud{db: db, done: make(chan response, 1), lease: rand.Text(), queue: queue, lock: lock}
	ok := false
	defer func() {
		if !ok {
			c.close()
		}
	}()
	c.cache = redis.NewClient(&redis.Options{Addr: "127.0.0.1:6379", Username: "personal_agent", Password: cfg.Redis, Protocol: 2, DisableIdentity: true, MaxRetries: -1})
	app.Session.Model = chat.Bridge{URL: cfg.URL, Key: strings.TrimSpace(string(key)), Budget: budget.New(c.cache)}
	got, e := c.cache.SetNX(ctx, lock, c.lease, 90*time.Second).Result()
	if e != nil {
		return nil, fmt.Errorf("Redis: %w", e)
	}
	if !got {
		return nil, errors.New("微信云端租约正在使用")
	}
	c.conn, e = amqp.DialConfig("amqp://"+cfg.Broker+"/personal_agent", amqp.Config{SASL: []amqp.Authentication{&amqp.PlainAuth{Username: "personal_agent", Password: cfg.Rabbit}}, Heartbeat: 10 * time.Second})
	if e != nil {
		return nil, fmt.Errorf("RabbitMQ: %w", e)
	}
	c.ch, e = c.conn.Channel()
	if e != nil {
		return nil, e
	}
	if _, e = c.ch.QueueDeclare(c.queue, true, false, false, false, nil); e != nil {
		return nil, e
	}
	if e = c.ch.Qos(1, 0, false); e != nil {
		return nil, e
	}
	if e = c.ch.Confirm(false); e != nil {
		return nil, e
	}
	c.stream, e = c.ch.Consume(c.queue, "", false, false, false, false, nil)
	if e != nil {
		return nil, e
	}
	ok = true
	return c, nil
}
func (c *cloud) publish(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	receipt, e := c.ch.PublishWithDeferredConfirmWithContext(ctx, "", c.queue, true, false, amqp.Publishing{DeliveryMode: amqp.Persistent, Body: []byte(id)})
	if e != nil {
		return e
	}
	ok, e := receipt.WaitContext(ctx)
	if e != nil || !ok {
		return errors.New("RabbitMQ 未确认")
	}
	return nil
}
func (c *cloud) health(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	n, e := c.cache.Eval(ctx, "if redis.call('get',KEYS[1])==ARGV[1] then return redis.call('expire',KEYS[1],90) end return 0", []string{c.lock}, c.lease).Int()
	if e != nil || n != 1 {
		return errors.New("Redis 租约失效")
	}
	if c.conn.IsClosed() {
		return errors.New("RabbitMQ 连接中断")
	}
	return c.db.Ping(ctx)
}
func notify(status string) {
	path := os.Getenv("NOTIFY_SOCKET")
	if path == "" {
		return
	}
	conn, e := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: path, Net: "unixgram"})
	if e == nil {
		defer conn.Close()
		conn.Write([]byte(status))
	}
}
func (b *bot) startCloud(ctx context.Context, dir string, db *postgres.Store, check bool) error {
	queue, lock := queueName, lockKey
	if b.tg != nil {
		queue, lock = tgQueueName, tgLockKey
	}
	c, e := connect(ctx, dir, b.app, db, queue, lock)
	if e != nil {
		return e
	}
	defer c.close()
	if e = c.health(ctx); e != nil {
		return e
	}
	if check {
		notes, e := b.app.Index.Load()
		if e != nil {
			return e
		}
		fmt.Println("PostgreSQL Redis RabbitMQ OK，知识条目", len(notes))
		_, e = b.app.Session.Model.Complete(ctx, chat.Request{Question: "只回答 OK"})
		if errors.Is(e, chat.NotReady) {
			fmt.Println("网关已连接，模型下载中")
			return nil
		}
		return e
	}
	b.cloud = c
	if e = b.startLearning(ctx, db); e != nil {
		return e
	}
	for _, j := range b.Jobs {
		if e = c.publish(ctx, j.ID); e != nil {
			return e
		}
	}
	// Keep model traffic and index maintenance out of the reminder event loop.
	maintenance, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	idx := b.app.Index
	go func() {
		defer close(done)
		tick := time.NewTicker(10 * time.Minute)
		defer tick.Stop()
		for {
			sub, cancel := context.WithTimeout(maintenance, 35*time.Second)
			docs, err := idx.Documents()
			if err == nil {
				err = db.Refresh(sub, docs)
			}
			cancel()
			if err != nil && maintenance.Err() == nil {
				fmt.Fprintln(os.Stderr, "向量刷新暂未完成，检索时重试")
			}
			select {
			case <-maintenance.Done():
				return
			case <-tick.C:
			}
		}
	}()
	defer func() { stop(); <-done }()
	if b.tg != nil {
		return b.serveTG(ctx)
	}
	return b.serve(ctx)
}
func (b *bot) dispatch(ctx context.Context, m amqp.Delivery) error {
	for _, j := range b.Jobs {
		if j.ID != string(m.Body) {
			continue
		}
		c := b.cloud
		ctx = dequeue(ctx, b.traceSource(), j.Trace, j.Created)
		started := time.Now()
		if isCoach(j.Line) && !b.coachEpochValid(j.Project, j.CoachEpoch) {
			return b.finish(response{traceCtx: ctx, started: started, msg: m, answer: coachDisabled})
		}
		c.busy = true
		app := *b.app
		worker := bot{app: &app, db: c.db, studyCoach: b.studyCoach, qualityEnabled: b.qualityEnabled, state: state{Project: j.Project}}
		// The worker only sees a value snapshot, never the event loop's map.
		worker.CoachSettings = map[string]coachSetting{j.Project: {Epoch: j.CoachEpoch}}
		app.Project = j.Project
		app.Session.Project = j.Project
		// Telegram previews stream through sendMessageDraft; the draft is
		// ephemeral and the queued sendMessage still persists the reply.
		var draft *tgDraft
		streamCtx := ctx
		if b.tg != nil && b.TG != nil {
			if chatID, e := strconv.ParseInt(b.TG.ChatID, 10, 64); e == nil && chatID != 0 {
				draft = newTGDraft(ctx, b.tg, chatID)
				streamCtx = chat.WithDelta(ctx, draft.push)
			}
		}
		go func() {
			if strings.HasPrefix(j.Line, "/resume ") {
				answer := worker.continueEpisode(streamCtx, j.Line)
				c.done <- response{traceCtx: ctx, started: started, msg: m, answer: answer, review: &reviewCitationGuard{Project: j.Project, Episode: true}, draft: draft}
				return
			}
			if isCoach(j.Line) {
				answer, guard, proposal := worker.coach(streamCtx, j.Line, time.Now())
				c.done <- response{traceCtx: ctx, started: started, msg: m, answer: answer, review: guard, proposal: proposal, draft: draft}
				return
			}
			if isQuizExplain(j.Line) {
				answer, guard := worker.explainQuiz(streamCtx, j.Line, time.Now())
				c.done <- response{traceCtx: ctx, started: started, msg: m, answer: answer, review: guard, draft: draft}
				return
			}
			if goal, ok := planRequest(j.Line); ok {
				at := j.Created
				if at.IsZero() {
					at = time.Now()
				}
				r, answer := worker.generate(streamCtx, goal, at)
				c.done <- response{traceCtx: ctx, started: started, msg: m, answer: answer, plan: &r, draft: draft}
				return
			}
			c.done <- response{traceCtx: ctx, started: started, msg: m, answer: worker.handle(streamCtx, j.Line, time.Now()), draft: draft}
		}()
		return nil
	}
	return m.Ack(false)
}
func (b *bot) finish(r response) error {
	b.cloud.busy = false
	if r.draft != nil {
		r.draft.stop()
	}
	for i, j := range b.Jobs {
		if j.ID != string(r.msg.Body) {
			continue
		}
		if r.traceCtx != nil {
			stage := "command"
			if r.plan != nil {
				stage = "plan"
			}
			observe.Step(r.traceCtx, stage, r.started, nil, 0)
		}
		first := len(b.Pending)
		if r.plan != nil {
			b.record(*r.plan, time.Now())
		}
		b.queueCoach(r.answer, j.Token, r.review, r.proposal, time.Now())
		b.traceReply(r.traceCtx, first, nil)
		b.Jobs = append(b.Jobs[:i], b.Jobs[i+1:]...)
		if e := b.save(); e != nil {
			if r.traceCtx != nil {
				observe.End(r.traceCtx, e)
			}
			return e
		}
		break
	}
	return r.msg.Ack(false)
}

// cloudRoutes enqueues cloud-eligible lines as RabbitMQ jobs and guards
// /reset while jobs are in flight. It only matches in cloud mode; the cache
// write-back defer is armed by routeMessage before these handlers run.
func cloudRoutes() []routeHandler {
	return []routeHandler{
		func(r *routeRequest) (bool, error) {
			b := r.b
			if b.cloud == nil {
				return false, nil
			}
			line := r.line
			if !strings.HasPrefix(line, "/") || strings.HasPrefix(line, "/ask ") || strings.HasPrefix(line, "/agent ") || strings.HasPrefix(line, "/recall ") || strings.HasPrefix(line, "/plan ") || isQuizExplain(line) || isCoach(line) {
				b.Jobs = append(b.Jobs, job{Trace: enqueueTrace(r.ctx), ID: r.id, Line: line, Project: b.Project, Token: r.in.Token, Created: r.now, CoachEpoch: b.CoachSettings[b.Project].Epoch})
				if e := b.save(); e != nil {
					return true, e
				}
				return true, b.cloud.publish(r.ctx, r.id)
			}
			return false, nil
		},
		func(r *routeRequest) (bool, error) {
			b := r.b
			if b.cloud == nil || r.cmd != "/reset" || len(b.Jobs) == 0 {
				return false, nil
			}
			b.queue("对话处理中，稍后再重置", r.in.Token)
			return true, b.save()
		},
	}
}
