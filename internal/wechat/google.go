package wechat

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"personal-agent/internal/google"
	"personal-agent/internal/observe"
)

// The same trusted binding as Run. No CLI option accepts a caller-supplied owner.
func GoogleOwner(dir string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "wechat.json"))
	if os.IsNotExist(err) {
		return "personal-cli", nil
	}
	var v struct{ Account account }
	if err != nil || json.Unmarshal(raw, &v) != nil || v.Account.Bot == "" || v.Account.Owner == "" {
		return "", errors.New("无法确认个人绑定账号")
	}
	return fmt.Sprintf("wechat-%x", sha256.Sum256([]byte(v.Account.Bot+"\x00"+v.Account.Owner))), nil
}

type googleJob struct {
	Trace *observe.Record `json:",omitempty"`
	ID    string
	Data  []byte
}
type googleData struct {
	Project, Epoch, Line, Token string
	Until                       time.Time
}
type googleResult struct {
	traceCtx context.Context
	req      googleData
	response google.Response
	id       string
}
type googleWorker struct {
	service *google.Service
	done    chan googleResult
	busy    bool
	next    time.Time
	retryAt time.Time
}

func (b *bot) startGoogle(ctx context.Context) (func(), error) {
	if b.app == nil || b.db == nil || b.file == "" {
		return func() {}, nil
	}
	svc, err := google.Open(filepath.Dir(b.file), b.app.Session.ID, b.db, b.app.Session.Model)
	if err != nil {
		return nil, err
	}
	if svc == nil {
		return func() {}, nil
	}
	stop, err := svc.Listen(ctx)
	if err != nil {
		return nil, err
	}
	b.googleWorker = googleWorker{service: svc, done: make(chan googleResult, 1)}
	return stop, nil
}

// Only a bound private inbound message can enqueue a command. Queue inputs and
// outbox results stay encrypted even inside the existing WeChat JSON snapshot.
func (b *bot) googleInput(ctx context.Context, id, line, token string, at time.Time) error {
	if slices.Contains(b.Seen, id) {
		return nil
	}
	b.markSeen(id, token)
	if b.googleWorker.service == nil {
		b.queue("个人 Google 功能尚未配置。", token)
		return b.save()
	}
	if len(b.GoogleJobs) >= 12 || len(line) > 8192 {
		b.queue("Google 请求过长或队列繁忙。", token)
		return b.save()
	}
	svc := b.googleWorker.service
	epoch, err := svc.CurrentEpoch(ctx)
	if err != nil {
		b.queue("请检查 Google 存储配置。", token)
		return b.save()
	}
	raw, _ := json.Marshal(googleData{b.Project, epoch, line, token, at.Add(10 * time.Minute)})
	b.GoogleJobs = append(b.GoogleJobs, googleJob{ID: id, Data: svc.Seal("request/"+id, raw), Trace: enqueueTrace(ctx)})
	return b.save()
}

func (b *bot) googleNext(ctx context.Context, now time.Time) {
	w := &b.googleWorker
	if w.service == nil || w.busy {
		return
	}
	req := googleData{Project: b.Project, Line: "poll", Token: b.Token}
	id := ""
	var guard *string
	if len(b.GoogleJobs) > 0 {
		if now.Before(w.retryAt) {
			return
		}
		w.retryAt = time.Time{}
		j := b.GoogleJobs[0]
		id = j.ID
		ctx = dequeue(ctx, "wechat", j.Trace, now)
		plain, e := w.service.Unseal("request/"+id, j.Data)
		if e != nil || json.Unmarshal(plain, &req) != nil || req.Project != b.Project || !now.Before(req.Until) {
			w.busy = true
			w.done <- googleResult{id: id, traceCtx: ctx, response: google.Response{Failed: true}}
			return
		}
		guard = &req.Epoch
	} else {
		if now.Before(w.next) || b.Token == "" {
			return
		}
		w.next = now.Add(5 * time.Minute)
	}
	w.busy = true
	go func() {
		result := w.service.ExecuteQueued(ctx, req.Project, req.Line, guard, id)
		w.done <- googleResult{req: req, response: result, id: id, traceCtx: ctx}
	}()
}
func (b *bot) googleFinish(ctx context.Context, v googleResult) error {
	w := &b.googleWorker
	w.busy = false
	if v.id != "" && !v.response.RetryAt.IsZero() && v.response.RetryAt.Before(v.req.Until) {
		// The other worker's lease is durable. Do not consume the delivery
		// while it may still recover a previously started model attempt.
		w.retryAt = v.response.RetryAt
		return nil
	}
	first := len(b.Pending)
	if v.traceCtx != nil && v.id != "" {
		ctx = v.traceCtx
		if v.response.Failed {
			observe.Fail(ctx)
		}
	}
	if v.id != "" && len(b.GoogleJobs) > 0 && b.GoogleJobs[0].ID == v.id {
		b.GoogleJobs = b.GoogleJobs[1:]
	}
	if v.response.Text != "" && v.req.Project == b.Project {
		parts := []rune(strings.TrimSpace(v.response.Text))
		for len(parts) > 0 {
			n := min(1000, len(parts))
			d := delivery{ID: "pa-" + rand.Text(), Token: v.req.Token}
			raw, _ := json.Marshal(googleData{Project: v.req.Project, Epoch: v.response.Epoch, Line: string(parts[:n]), Until: time.Now().Add(10 * time.Minute)})
			d.Google = w.service.Seal("reply/"+d.ID, raw)
			b.Pending = append(b.Pending, d)
			parts = parts[n:]
		}
	}
	// Only the explicitly requested minute budget reaches the existing coach.
	// Never copy provider text into a task, note, chat turn or command.
	if n := v.response.Prep; v.id != "" && !v.response.Failed && n >= 10 && n <= 120 && v.req.Project == b.Project {
		cmd := fmt.Sprintf("/coach %d recap", n)
		epoch, e := w.service.CurrentEpoch(ctx)
		if e == nil && epoch == v.response.Epoch && !b.CoachSettings[b.Project].Disabled {
			if b.cloud != nil {
				count := 0
				for _, j := range b.Jobs {
					if isCoach(j.Line) {
						count++
					}
				}
				if count < 3 {
					id := "google-prep-" + rand.Text()
					b.Jobs = append(b.Jobs, job{Trace: enqueueTrace(ctx), ID: id, Line: cmd, Project: b.Project, Token: v.req.Token, Created: time.Now(), CoachEpoch: b.CoachSettings[b.Project].Epoch})
					if err := b.save(); err != nil {
						return err
					}
					return b.cloud.publish(ctx, id)
				}
				b.queue("教练正在处理其他任务，请稍后重试。", v.req.Token)
			} else {
				now := time.Now()
				reply, guard, proposal := b.coach(ctx, cmd, now)
				b.queueCoach(reply, v.req.Token, guard, proposal, now)
			}
		}
	}
	if v.id != "" {
		b.traceReply(ctx, first, nil)
	}
	if v.id == "" && v.response.Text == "" {
		return nil
	}
	return b.save()
}
func (b *bot) googleText(ctx context.Context, d *delivery, at time.Time) string {
	if len(d.Google) == 0 {
		return d.Text
	}
	stale := "Google 回复已过期或授权已变化，请重新查询。"
	svc := b.googleWorker.service
	if svc == nil {
		return stale
	}
	raw, e := svc.Unseal("reply/"+d.ID, d.Google)
	var v googleData
	if e != nil || json.Unmarshal(raw, &v) != nil || v.Project != b.Project || !at.Before(v.Until) {
		return stale
	}
	epoch, e := svc.CurrentEpoch(ctx)
	if e != nil || epoch != v.Epoch {
		return stale
	}
	return v.Line
}

// googleRoutes registers personal calendar/mail commands. Natural-language
// triggers only apply once a Google service is configured; slash commands
// always route so /google help and errors reach the user.
func googleRoutes() []routeHandler {
	return []routeHandler{func(r *routeRequest) (bool, error) {
		cmd, ok := google.Command(r.line)
		if !ok || (r.b.googleWorker.service == nil && !strings.HasPrefix(r.line, "/")) {
			return false, nil
		}
		return true, r.b.googleInput(r.ctx, r.id, cmd, r.in.Token, r.now)
	}}
}
