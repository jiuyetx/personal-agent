// Package cli handles terminal IO and the boundary between local and model commands.
package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/episode"
	"personal-agent/internal/knowledge"
	"personal-agent/internal/memory"
	"personal-agent/internal/observe"
	"personal-agent/internal/policy"
)

const Help = `直接输入问题进行多轮对话，模型使用最近 6 轮普通问答。
/search 关键词             本机检索，多个关键词用空格隔开
/read ID                   从索引读取一条完整记录
/plan 目标                 用本机 Qwen 生成计划预览，不执行写操作
/agent 问题                从精选笔记中查证并引用来源
/ask 关键词 | 问题         将最多 3 条命中摘要片段交给模型，独立回答
/project career            限定检索及记忆项目，/project all 取消限制
/remember 偏好 语言=中文    直接保存，末尾可加 | 30d。类型为偏好、事实或决策
/memories [关键词]         当前范围生效的记忆
/recall 问题               查找全局和当前项目中的相关记忆
/merge ID1 ID2 | 内容      本机合并，沿用第一条的主题及有效期
/pending                   查看待确认的记忆
/confirm ID                确认候选并替换同主题记录
/forget ID                 停用该条记忆，聊天记录仍保留
/sync                      从专用 Obsidian 收件箱导入候选并刷新展示页
` + episode.Help + `
/trace [stats|ID]          查看脱敏链路和用量统计
/history                   查看当前可续聊的最近 6 轮
/reset                     开启新上下文，数据库历史保留
/help                      查看帮助
/quit                      退出`

type App struct {
	Index   knowledge.Index
	Session chat.Session
	Project string
	Limit   int
	Out     io.Writer
}

func (a *App) Run(ctx context.Context, in io.Reader) error {
	fmt.Fprintln(a.Out, "Personal Agent · /help 查看命令 · /quit 退出")
	a.Session.Project = a.Project
	if a.Project != "" {
		fmt.Fprintln(a.Out, "当前项目：", a.Project)
	}
	if a.Session.Store != nil {
		snap, err := a.Session.Load(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintf(a.Out, "PostgreSQL · 会话 %s · 已恢复 %d 轮上下文\n", a.Session.ID, len(snap.History))
	} else {
		fmt.Fprintln(a.Out, "临时模式 · 退出后不保留会话")
	}
	if a.Session.Memory != nil {
		fmt.Fprintln(a.Out, "长期记忆已开启 · 普通对话会参考已确认记忆 · /pending 审阅候选 · /memories 查看")
	}
	fmt.Fprintln(a.Out, "/search 和 /read 仅在本机处理。普通对话与 /ask 使用 Codex。")
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 4096), 64<<10)
	for {
		fmt.Fprint(a.Out, "\n你 > ")
		if !scanner.Scan() {
			return scanner.Err()
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "/quit" || line == "/exit" {
			return nil
		}
		if line == "" {
			continue
		}
		if err := a.Execute(ctx, line); err != nil {
			fmt.Fprintln(a.Out, "提示：", err)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
}

func (a *App) Execute(ctx context.Context, line string) (err error) {
	if cmd, arg, _ := strings.Cut(strings.TrimSpace(line), " "); cmd == "/trace" {
		fmt.Fprintln(a.Out, observe.Query(ctx, arg))
		return nil
	}
	if !observe.Active(ctx) && !observe.Enabled(ctx) && observe.Limit("PA_MAX_MODEL_CALLS") != 0 {
		// Temporary chat still enforces the request limit without a disk journal.
		ctx = observe.New(ctx, "cli", "", time.Now())
	}
	if !observe.Active(ctx) && observe.Enabled(ctx) {
		now := time.Now()
		ctx = observe.Start(ctx, "cli", "", now)
		defer func() { observe.Step(ctx, "command", now, err, 0); observe.End(ctx, err) }()
	}
	if cmd, ok := episode.Command(line); ok {
		if err := a.authorize(ctx, "episode.recall", policy.Read); err != nil {
			return err
		}
		q, err := episode.Parse(cmd, time.Now())
		if err != nil {
			return err
		}
		a.Session.Project = a.Project
		msg, id, err := a.Session.Recall(ctx, q, nil)
		if err != nil {
			return err
		}
		if id != "" {
			sub, cancel := context.WithTimeout(ctx, 90*time.Second)
			defer cancel()
			msg, err = a.Session.Continue(sub, id, q.Prompt)
			if err != nil {
				return err
			}
		}
		fmt.Fprintln(a.Out, msg)
		return nil
	}
	cmd, arg, _ := strings.Cut(strings.TrimSpace(line), " ")
	arg = strings.TrimSpace(arg)
	switch cmd {
	case "/plan":
		return a.preview(ctx, arg)
	case "/recall", "/merge", "/remember", "/memories", "/pending", "/confirm", "/forget", "/sync":
		return a.memoryCommand(ctx, cmd, arg)
	case "/help":
		fmt.Fprintln(a.Out, Help)
	case "/history":
		if err := a.authorize(ctx, "history.read", policy.Read); err != nil {
			return err
		}
		snap, err := a.Session.Load(ctx)
		if err != nil {
			return err
		}
		if len(snap.History) == 0 {
			fmt.Fprintln(a.Out, "暂无对话。")
		}
		for _, turn := range snap.History {
			fmt.Fprintf(a.Out, "你 > %s\n助手 > %s\n", turn.Question, turn.Answer)
		}
	case "/reset":
		if err := a.authorize(ctx, "history.reset", policy.Write); err != nil {
			return err
		}
		if err := a.Session.Reset(ctx); err != nil {
			return err
		}
		if a.Session.Store != nil {
			fmt.Fprintln(a.Out, "已开启新上下文，之前的记录仍保留在数据库。")
		} else {
			fmt.Fprintln(a.Out, "已清空当前对话。")
		}
	case "/project":
		if arg == "all" {
			a.Project = ""
		} else if arg != "" {
			a.Project = arg
		}
		a.Session.Project = a.Project
		name := a.Project
		if name == "" {
			name = "全部"
		}
		fmt.Fprintln(a.Out, "当前项目：", name)
	case "/read":
		if err := a.authorize(ctx, "notes.read", policy.Read); err != nil {
			return err
		}
		n, err := a.Index.Read(arg)
		if err != nil {
			return err
		}
		if a.Project != "" && n.Project != a.Project {
			return fmt.Errorf("该记录不在当前项目内")
		}
		fmt.Fprintf(a.Out, "[%s] %s · %s\n%s\n\n%s\n", n.ID, n.Title, n.Date, n.Path, n.Text)
	case "/agent":
		return a.research(ctx, arg)
	case "/search", "/ask":
		if err := a.authorize(ctx, "search_notes", policy.Read); err != nil {
			return err
		}
		query, question, split := strings.Cut(arg, "|")
		if !split {
			question = query
		}
		if cmd == "/ask" && strings.TrimSpace(question) == "" {
			return fmt.Errorf("用法 /ask 关键词 | 问题")
		}
		limit := a.Limit
		if cmd == "/ask" {
			limit = min(limit, 3)
		}
		before := time.Now()
		hits, err := a.Index.Search(query, a.Project, limit)
		observe.Step(ctx, "knowledge", before, err, len(hits))
		if err != nil {
			return err
		}
		if len(hits) == 0 {
			fmt.Fprintln(a.Out, "没有匹配记录。试试更短的关键词或 /project all。")
			return nil
		}
		var evidence []chat.Evidence
		for _, h := range hits {
			fmt.Fprintf(a.Out, "[%s] %s · %s · %s\n  %s\n", h.ID, h.Title, h.Project, h.Date, h.Path)
			if cmd == "/search" {
				fmt.Fprintln(a.Out, " ", h.Snippet)
			}
			evidence = append(evidence, chat.Evidence{ID: h.ID, Title: h.Title, Date: h.Date, Snippet: h.Snippet})
		}
		if cmd == "/ask" {
			return a.reply(ctx, strings.TrimSpace(question), evidence)
		}
	default:
		if strings.HasPrefix(cmd, "/") {
			return fmt.Errorf("未知命令，输入 /help 查看用法")
		}
		return a.reply(ctx, line, nil)
	}
	return nil
}

func (a *App) reply(ctx context.Context, q string, refs []chat.Evidence) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	fmt.Fprintln(a.Out, "正在等待 Codex…")
	a.Session.Project = a.Project
	if a.Session.Memory != nil && len(refs) == 0 && memory.Explicit(q) {
		if _, ok := memory.Extract(q, a.Project); !ok {
			return fmt.Errorf("未发送或保存。请检查敏感信息、长度和项目名。决策请先 /project 选择项目，也可以使用 /remember 类型 主题=内容")
		}
	}
	answer, err := a.Session.Reply(ctx, q, refs)
	if err != nil {
		return err
	}
	fmt.Fprintln(a.Out, "助手 >", answer)
	if a.Session.Memory != nil && len(refs) == 0 {
		if _, ok := memory.Extract(q, a.Project); ok {
			fmt.Fprintln(a.Out, "已提交记忆提取任务。用 /memories 或 /pending 查看结果。")
		}
	}
	return nil
}
