package wechat

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"personal-agent/internal/analytics"
	"personal-agent/internal/chat"
	"personal-agent/internal/cli"
	"personal-agent/internal/episode"
	"personal-agent/internal/google"
	"personal-agent/internal/learning"
	"personal-agent/internal/observe"
	"personal-agent/internal/orchestrator"
	"personal-agent/internal/planner"
	"personal-agent/internal/postgres"
	"personal-agent/internal/tools"
	"personal-agent/internal/workflow"
)

func displayQR(path string) {
	if runtime.GOOS == "darwin" {
		_ = exec.Command("open", path).Run()
	}
}

type delivery struct {
	Trace           *observe.Record      `json:",omitempty"`
	TraceID         string               `json:",omitempty"`
	WorkflowID      string               `json:",omitempty"`
	Google          []byte               `json:",omitempty"`
	Review          *reviewCitationGuard `json:",omitempty"`
	CoachID         string               `json:",omitempty"`
	CoachLast       bool                 `json:",omitempty"`
	TrialID         string               `json:",omitempty"`
	ID, Text, Token string
	Attempts        int
	Next            time.Time
}
type state struct {
	TG                     *tgIdentity             `json:",omitempty"`
	Workflows              []workflow.Run          `json:",omitempty"`
	GoogleJobs             []googleJob             `json:",omitempty"`
	Actions                tools.Ledger            `json:",omitzero"`
	CoachSettings          map[string]coachSetting `json:",omitempty"`
	CoachTraces            map[string]coachTrace   `json:",omitempty"`
	LearningPollAt         time.Time               `json:",omitzero"`
	DataOps                dataOpsSettings
	CoachProposals         map[string]coachProposal `json:",omitempty"`
	CoachUsage             map[string]*coachUsage   `json:",omitempty"`
	Trials                 map[string]*projectTrial `json:",omitempty"`
	Retests                map[string]retestCycle   `json:",omitempty"`
	MistakeDrafts          map[string]mistakeDraft  `json:",omitempty"`
	LearningQuery          *analytics.Conversation  `json:",omitempty"`
	Digest                 digestSettings
	Plans                  []planner.Run
	Jobs                   []job
	Account                account
	Cursor, Token, Project string
	Seen                   []string
	Pending                []delivery
	Tasks                  []task
	Serial                 int
}
type bot struct {
	// Only the event loop sets this while accepting a synchronous reply.
	inboundTrace    context.Context
	googleWorker    googleWorker
	qualityEnabled  bool
	nextQualityScan time.Time
	learningTools   *tools.Registry
	studyCoach      *orchestrator.Engine
	cloud           *cloud
	db              *postgres.Store
	events          *[]learning.Event
	state
	file string
	app  *cli.App
	tg   *tgRuntime
}

// pushReady reports whether proactive pushes (digest, dataops alerts) can
// reach the owner. WeChat needs a stored context token; Telegram only needs
// a bound chat.
func (b *bot) pushReady() bool {
	if b.tg != nil {
		return b.TG != nil && b.TG.ChatID != ""
	}
	return b.Token != ""
}

func (b *bot) channelName() string {
	if b.tg != nil {
		return "Telegram"
	}
	return "微信"
}

func (b *bot) setProject(project string) {
	if b.Project != project {
		b.Project = project
		b.LearningQuery = nil
	}
}

func (b *bot) save() error {
	if b.db != nil {
		data, e := b.state.databaseJSON()
		if e != nil {
			return e
		}
		return b.db.SaveWechat(b.app.Session.ID, data)
	}
	f, e := os.CreateTemp(filepath.Dir(b.file), "wx-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	e = json.NewEncoder(f).Encode(b.state)
	if e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), b.file)
}
func Run(ctx context.Context, dir string, app *cli.App) error {
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	lock, e := os.OpenFile(filepath.Join(dir, "wechat.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return e
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return errors.New("已有微信进程，请先停止")
	}
	b := bot{app: app, qualityEnabled: true, file: filepath.Join(dir, "wechat.json")}
	raw, e := os.ReadFile(b.file)
	if e == nil {
		if json.Unmarshal(raw, &b.state) != nil {
			return errors.New("微信状态文件损坏")
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	if app == nil {
		a, e := login(ctx, dir)
		if e != nil {
			return e
		}
		if b.Account.Owner != "" && (b.Account.Owner != a.Owner || b.Account.Bot != a.Bot) {
			return errors.New("绑定身份已变化，拒绝继承旧账号数据")
		}
		b.Account = a
		if e = b.save(); e != nil {
			return e
		}
		fmt.Println("微信绑定成功。运行 personal-agent wechat serve 后向机器人发送 /help")
		return nil
	}
	mode := os.Getenv("PA_CLOUD")
	if mode == "check" {
		return b.startCloud(ctx, dir, app.Session.Store.(*postgres.Store), true)
	}
	if mode == "" {
		if _, err := os.Stat(filepath.Join(dir, "cloud.active")); err == nil {
			return errors.New("已切换到云端，禁止本地重复轮询")
		}
	}
	a := b.Account
	if !trusted(a.Base) || a.Owner == "" || a.Bot == "" || a.Token == "" {
		return errors.New("请先运行 personal-agent wechat login")
	}
	app.Session.ID = fmt.Sprintf("wechat-%x", sha256.Sum256([]byte(a.Bot+"\x00"+a.Owner)))
	if app.Project != "" {
		b.setProject(app.Project)
	}
	fmt.Println("微信个人助手已启动，仅处理绑定者私聊。Ctrl+C 停止。")
	if mode == "serve" {
		return b.startCloud(ctx, dir, app.Session.Store.(*postgres.Store), false)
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
	return b.serve(ctx)
}

func (b *bot) queue(s, token string) {
	first := len(b.Pending)
	chars := []rune(strings.TrimSpace(s))
	for len(chars) > 0 {
		n := min(1000, len(chars))
		b.Pending = append(b.Pending, delivery{ID: "pa-" + rand.Text(), Text: string(chars[:n]), Token: token})
		chars = chars[n:]
	}
	// Persist a checkpoint with the original outbox write even if the process
	// stops before advancing its poll cursor.
	if first < len(b.Pending) && b.inboundTrace != nil {
		b.attachTrace(first, checkpoint(b.inboundTrace))
	}
}

func (b *bot) markSeen(id, token string) {
	b.Seen = append(b.Seen, id)
	if len(b.Seen) > 2048 {
		b.Seen = b.Seen[1:]
	}
	if token != "" {
		b.Token = token
	}
}

// inbound is the channel-neutral shape every transport normalizes into
// before command routing. Token is the channel reply context (WeChat
// context_token); channels without one leave it empty.
type incoming struct {
	ID        string
	Text      string
	Token     string
	CreatedMS int64
}

func (b *bot) accept(ctx context.Context, m message) error {
	return b.acceptAt(ctx, m, time.Now())
}

func (b *bot) acceptAt(ctx context.Context, m message, now time.Time) error {
	if b.Account.Owner == "" || b.Account.Bot == "" || m.Kind != 1 || m.From != b.Account.Owner || m.Group != "" || (m.To != "" && m.To != b.Account.Bot) || m.State == 1 || len(m.Items) != 1 || m.Items[0].Type != 1 {
		return nil
	}
	line := strings.TrimSpace(m.Items[0].Text.Text)
	if line == "" {
		return nil
	}
	in := incoming{ID: strings.Trim(string(m.ID), "\""), Text: line, Token: m.Token, CreatedMS: m.CreatedMS}
	if in.ID == "" || in.ID == "null" || in.ID == "0" {
		in.ID = m.Client
	}
	return b.acceptInbound(ctx, in, now)
}

func messageKey(id string) string {
	return fmt.Sprintf("pa:seen:%x", sha256.Sum256([]byte(id)))
}

func (b *bot) traceSource() string {
	if b.tg != nil {
		return "telegram"
	}
	return "wechat"
}

func (b *bot) acceptInbound(ctx context.Context, in incoming, now time.Time) error {
	if in.Text == "" || in.ID == "" {
		return nil
	}
	line := in.Text
	id := in.ID
	if slices.Contains(b.Seen, id) {
		// Count an existing receipt without routing the command a second time.
		if b.db != nil {
			return b.db.RecordWechatRedelivery(ctx, b.app.Session.ID, messageKey(id), now)
		}
		return nil
	}
	return b.traceCommand(ctx, in, id, line, now)
}

func (b *bot) routeMessage(ctx context.Context, in incoming, id, line string, now time.Time) error {
	key := messageKey(id)
	if strings.Fields(line)[0] == "/task" {
		return b.workflowMessage(ctx, id, key, line, in.Token, now)
	}
	if cmd, ok := google.Command(line); ok && (b.googleWorker.service != nil || strings.HasPrefix(line, "/")) {
		return b.googleInput(ctx, id, cmd, in.Token, now)
	}
	if action, ok := actionLine(line, now); ok {
		return b.applyTool(ctx, id, key, action, in.Token, now)
	}
	episodic, isEpisode := episode.Command(line)
	if isEpisode {
		line = episodic
	} else if b.learningTools != nil {
		line = b.learningShortcut(line, now)
	}
	fields := strings.Fields(line)
	cmd := fields[0]
	switch cmd {
	case "/mistake":
		return b.mistakeCommand(ctx, id, key, line, in.Token, now)
	case "/quiz", "/answer", "/retest":
		if !isQuizExplain(line) {
			return b.quizCommand(ctx, id, key, line, in.Token, now)
		}
	case "/approve", "/done", "/undo", "/carry":
		if b.db != nil {
			return b.applyLearning(ctx, id, key, line, in.Token, now, messageSourceTime(in.CreatedMS, now))
		}
	case "/coach":
		if len(fields) >= 2 && fields[1] == "review" {
			return b.quizCommand(ctx, id, key, line, in.Token, now)
		}
		if b.db != nil && (isCoachChoice(line) || isCoachSkip(line)) {
			return b.applyLearning(ctx, id, key, line, in.Token, now, messageSourceTime(in.CreatedMS, now))
		}
	}
	if cmd == "/learn" {
		return b.learn(ctx, id, key, line, in.Token, now)
	}
	if b.cloud != nil && b.cloud.cache.Get(ctx, key).Val() == "1" {
		return nil
	}

	b.markSeen(id, in.Token)
	if isEpisode {
		return b.recallEpisode(ctx, id, line, in.Token, now)
	}
	if cmd == "/coach" && len(fields) == 2 {
		if reply, handled := b.coachControl(fields[1]); handled {
			b.queueGuarded(reply, in.Token, &reviewCitationGuard{Project: b.Project})
			return b.save()
		}
	}
	if cmd == "/trial" {
		b.runTrial(ctx, line, in.Token, now)
		return b.save()
	}
	if cmd == "/dataops" {
		b.queue(b.dataOpsCommand(ctx, line, now), in.Token)
		return b.save()
	}
	if b.qualityEnabled && (cmd == "/brief" || cmd == "/review-day") && !b.evaluationReady(ctx, b.Project, now) {
		b.queue(evaluationHeld, in.Token)
		return b.save()
	}

	if reply, handled := b.workflowCommand(line, now); handled {
		b.queue(reply, in.Token)
		return b.save()
	}
	if cmd == "/project" {
		b.queue(b.handle(ctx, line, now), in.Token)
		err := b.save()
		if err == nil && b.cloud != nil {
			b.cloud.cache.Set(ctx, key, "1", 24*time.Hour)
		}
		return err
	}
	if isCoach(line) {
		if _, _, ok := parseCoach(line); !ok {
			b.queue(coachHelp, in.Token)
			return b.save()
		}
		if b.CoachSettings[b.Project].Disabled {
			b.queueGuarded("教练已关闭，使用原推荐。\n"+b.recommend(now), in.Token, &reviewCitationGuard{Project: b.Project})
			return b.save()
		}
		if b.cloud != nil {
			waiting := 0
			for _, j := range b.Jobs {
				if isCoach(j.Line) {
					waiting++
				}
			}
			if waiting >= 3 {
				b.queue("学习教练已有 3 个请求，请等当前结果。", in.Token)
				return b.save()
			}
		}
	}
	if goal, planning := planRequest(line); planning {
		if _, _, ok := planTopic(goal); !ok || len([]rune(goal)) > 1200 {
			b.queue("用法 /plan 目标，或 /plan #Go 学习目标（1–1200 字）", in.Token)
			return b.save()
		}
		if b.planCapacityReached(now) {
			b.queue("请先处理已有草稿和待归档计划。", in.Token)
			return b.save()
		}
		line = "/plan " + goal
		if b.cloud == nil {
			r, answer := b.generate(ctx, goal, now)
			b.record(r, now)
			b.queue(answer, in.Token)
			return b.save()
		}
	}
	if b.cloud != nil {
		defer func() { b.cloud.cache.Set(ctx, key, "1", 24*time.Hour) }()
		if !strings.HasPrefix(line, "/") || strings.HasPrefix(line, "/ask ") || strings.HasPrefix(line, "/agent ") || strings.HasPrefix(line, "/recall ") || strings.HasPrefix(line, "/plan ") || isQuizExplain(line) || isCoach(line) {
			b.Jobs = append(b.Jobs, job{Trace: enqueueTrace(ctx), ID: id, Line: line, Project: b.Project, Token: in.Token, Created: now, CoachEpoch: b.CoachSettings[b.Project].Epoch})
			if e := b.save(); e != nil {
				return e
			}
			return b.cloud.publish(ctx, id)
		}
		if cmd == "/reset" && len(b.Jobs) > 0 {
			b.queue("对话处理中，稍后再重置", in.Token)
			return b.save()
		}
	}
	if isCoach(line) {
		reply, guard, proposal := b.coach(ctx, line, now)
		b.queueCoach(reply, in.Token, guard, proposal, now)
		return b.save()
	}
	if isQuizExplain(line) {
		reply, guard := b.explainQuiz(ctx, line, now)
		b.queueReview(reply, in.Token, guard, now)
		return b.save()
	}
	if e := b.save(); e != nil {
		return e
	}
	answer := b.handle(ctx, line, time.Now())
	b.queue(answer, in.Token)
	return b.save()
}

func (b *bot) handle(ctx context.Context, line string, now time.Time) string {
	cmd, _, _ := strings.Cut(line, " ")
	switch cmd {
	case "/help":
		return "直接发文字聊天。/project agent 切换项目，/project all 返回全局。\n" + episode.Help + "\n/plan 安排明天的学习计划，上午九点提醒我\n/progress 查看进度，/done 计划编号 步骤编号 [实际分钟] 标记完成\n/carry 顺延建议，/recommend 推荐学习\n/learn week [日期] 查询周报，/learn notes 关键词 查笔记，/learn quiz [考点] 查测验\n/learn ask 上周完成率，接着 /learn ask 按主题拆开\n/quiz [考点] 领题，/quiz diagnose 计划编号 [考点] 做首次诊断，/quiz code go 练习代码题，/answer 题号 答案，/quiz history 查看答卷，/quiz explain 题号 查错题的原理和反例\n/coach 45 查归因和复习草稿，/coach 45 recap 加看近两周顺延和隔周错题；选方案后用 /approve 确认，/coach 45 multi 查看笔记复习建议，/coach stats 查看采纳率\n/coach review 汇总试用、正式采纳和七天复测\n/coach trace 查看运行步骤，/coach on 或 /coach off 切换当前项目教练\n/trial guide 体验 Go 并发四轮对照，/trial stats 查进度，/trial review 复盘配对\n/retest 查看七天复测；/mistake 校对由本机截图识别生成的错题\n/brief 晨报，/review-day 复盘，/digest 设置定时推送\n/dataops 查数据水位，/dataops on 开启异常预警\n/memory-check 查看记忆检查\n/plans 查看记录，/plan-info 编号 查看详情\n/approve 编号 both 确认提醒和归档，/reject 编号 放弃\n/search 关键词\n/read ID\n/ask 关键词 | 问题\n/agent 用自然语言查笔记\n/agent 查记忆 我平时怎么去公司？\n/recall 问题\n/agent 查看提醒、取消提醒 2\n/history、/reset、/memories、/pending\n/remember 偏好 语言=中文\n明天上午九点提醒我准备面试\n/remind 10m 休息\n/daily 08:30 读书\n/reminders、/cancel 编号\n/trace [stats 或编号] 查看脱敏链路\n/google help 查看个人日历和邮件命令\n/task 后台复习、监控笔记、暂停或继续任务\n/tools 查看工具和权限，/tools pending 查看待审批操作，/tools audit 查记录\n时间按北京时间。确认、删除记忆及同步请在本机操作。"
	case "/search", "/read", "/ask", "/agent", "/recall", "/project", "/history", "/reset", "/remember", "/memories", "/pending":
	default:
		if strings.HasPrefix(line, "/") {
			return b.channelName() + "端不支持该命令，请查看 /help"
		}
	}
	var out strings.Builder
	b.app.Out = &out
	b.app.Project = b.Project
	b.app.Session.Project = b.Project
	if e := b.app.Execute(ctx, line); e != nil {
		observe.Fail(ctx)
		if errors.Is(e, chat.Offline) || errors.Is(e, chat.NotReady) || errors.Is(e, chat.Busy) || errors.Is(e, observe.ErrBudget) {
			return e.Error()
		}
		return "处理失败，请检查命令格式或本机服务。输入 /help 查看用法。"
	}
	if cmd == "/reset" {
		b.Pending = slices.DeleteFunc(b.Pending, func(d delivery) bool {
			return d.Review != nil && d.Review.Episode && d.Review.Project == b.Project
		})
	}
	b.setProject(b.app.Project)
	s := strings.Replace(out.String(), "正在等待 Codex…\n", "", 1)
	return strings.TrimPrefix(s, "助手 > ")
}

func (b *bot) flush(ctx context.Context, now time.Time) error {
	for len(b.Pending) > 0 {
		d := &b.Pending[0]
		if d.Next.After(now) {
			break
		}
		b.checkReview(d, now)
		b.checkTrial(d, now)
		var e error
		started := time.Now()
		if b.tg != nil {
			chatID := ""
			if b.TG != nil {
				chatID = b.TG.ChatID
			}
			e = b.tg.send(ctx, chatID, b.googleText(ctx, d, now))
			if rl, ok := e.(*tgRateLimit); ok {
				d.Next = now.Add(rl.After)
				fmt.Fprintln(os.Stderr, "Telegram 限流，按 retry_after 重试")
				return b.save()
			}
		} else {
			msg := object{"from_user_id": "", "to_user_id": b.Account.Owner, "client_id": d.ID, "message_type": 2, "message_state": 2, "item_list": []object{{"type": 1, "text_item": object{"text": b.googleText(ctx, d, now)}}}}
			if d.Token != "" {
				msg["context_token"] = d.Token
			}
			_, e = b.Account.call(ctx, "sendmessage", object{"msg": msg})
		}
		b.traceDelivery(ctx, d, started, e, errors.Is(e, expired) || errors.Is(e, errTGAuth) || ctx.Err() != nil || (e != nil && d.Attempts < 4))
		if errors.Is(e, expired) || errors.Is(e, errTGAuth) {
			return e
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e != nil {
			d.Attempts++
			if d.Attempts < 5 {
				d.Next = now.Add(time.Second * (1 << d.Attempts))
				fmt.Fprintln(os.Stderr, "消息发送失败，等待重试", e)
				return b.save()
			}
			fmt.Fprintln(os.Stderr, "消息发送失败，已达五次上限，放弃本段", e)
		}
		b.recordCoachDelivery(d, now, e == nil)
		b.recordTrialDelivery(d, e == nil)
		b.Pending = b.Pending[1:]
		if e = b.save(); e != nil {
			return e
		}
	}
	return nil
}

func (b *bot) serve(ctx context.Context) error {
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
	// Only the event loop mutates state. Polling never blocks the reminder clock.
	updates := make(chan result, 1)
	failures := make(chan error, 1)
	a := b.Account
	poll := func(cursor string) {
		go func() {
			r, e := a.call(ctx, "getupdates", object{"get_updates_buf": cursor})
			if e != nil {
				failures <- e
			} else {
				updates <- r
			}
		}()
	}
	poll(b.Cursor)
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
	flows := newFlowWorkers()
	var retry <-chan time.Time
	delay := time.Second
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
				return errors.New("微信轮询连续失败")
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
			if errors.Is(e, expired) {
				return e
			}
			fmt.Fprintln(os.Stderr, "微信轮询失败，将重试", e)
			retry = time.After(delay)
			delay = min(delay*2, time.Minute)
		case <-retry:
			poll(b.Cursor)
			retry = nil
		case r := <-updates:
			lastPoll = time.Now()
			notify("READY=1")
			delay = time.Second
			for _, m := range r.Messages {
				if e := b.accept(ctx, m); e != nil {
					return e
				}
			}
			// A poll watermark advances only after all messages in the batch
			// were handled successfully. Coalesce empty polls to one write/min.
			advance := r.Cursor != "" && b.Cursor != r.Cursor
			if advance {
				b.Cursor = r.Cursor
			}
			if b.qualityEnabled && (advance || lastPoll.Sub(b.LearningPollAt) >= time.Minute) {
				b.LearningPollAt = lastPoll
				advance = true
			}
			if advance {
				if e := b.save(); e != nil {
					return e
				}
			}
			retry = time.After(500 * time.Millisecond)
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
		expiredTools := b.Actions.Expire(now)
		if b.digestDue(now) || changed || qualityChecked || expiredTools {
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
			return e
		}
	}
}
