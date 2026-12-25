package cli

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"personal-agent/internal/memory"
	"personal-agent/internal/observe"
	"personal-agent/internal/policy"
)

func (a *App) memoryCommand(ctx context.Context, cmd, arg string) (err error) {
	start := time.Now()
	defer func() { observe.Step(ctx, "memory", start, err, 0) }()
	tool, risk := "", policy.Write
	switch cmd {
	case "/recall":
		tool, risk = "search_memory", policy.Read
	case "/memories", "/pending":
		tool, risk = "memory.list", policy.Read
	case "/merge":
		tool = "memory.merge"
	case "/remember":
		tool = "memory.save"
	case "/forget":
		tool = "memory.forget"
	case "/confirm":
		tool = "memory.confirm"
	case "/sync":
		tool = "memory.sync"
	}
	if err := a.authorize(ctx, tool, risk); err != nil {
		return err
	}
	s := a.Session.Memory
	if s == nil {
		return errors.New("临时模式不读写长期记忆")
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if err := s.Wait(ctx); err != nil {
		if cmd != "/sync" {
			return err
		}
		s.Wake()
		if err = s.Wait(ctx); err != nil {
			return err
		}
	}
	switch cmd {
	case "/recall":
		if arg == "" {
			return errors.New("用法 /recall 问题")
		}
		lines, err := s.Search(ctx, a.Project, arg, false)
		if err != nil {
			return err
		}
		if len(lines) == 0 {
			fmt.Fprintln(a.Out, "没有匹配的有效记忆。")
		}
		for _, line := range lines {
			fmt.Fprintln(a.Out, line)
		}
		return nil
	case "/merge":
		ids, text, _ := strings.Cut(arg, "|")
		parts := strings.Fields(ids)
		merger, ok := s.DB.(interface {
			Merge(context.Context, string, int64, int64, string) (memory.Item, error)
		})
		if !ok || len(parts) != 2 {
			return errors.New("用法 /merge 保留编号 另一编号 | 合并后的内容")
		}
		first, e1 := strconv.ParseInt(parts[0], 10, 64)
		second, e2 := strconv.ParseInt(parts[1], 10, 64)
		if e1 != nil || e2 != nil || first <= 0 || second <= 0 {
			return errors.New("请输入有效编号")
		}
		item, e := merger.Merge(ctx, a.Project, first, second, strings.TrimSpace(text))
		if e != nil {
			return e
		}
		fmt.Fprintln(a.Out, "已合并", item.Label(), item.Deadline())
	case "/sync":
		count, err := s.Sync(ctx, true)
		if err != nil {
			return err
		}
		fmt.Fprintf(a.Out, "同步完成，新处理收件箱 %d 行。/pending 查看候选。\n", count)
		return nil
	case "/memories", "/pending":
		items, err := s.DB.List(ctx)
		if err != nil {
			return err
		}
		n := 0
		for _, i := range items {
			if (cmd == "/pending") != (i.Status == "pending") {
				continue
			}
			if a.Project != "" && i.Scope != a.Project && i.Scope != memory.Global {
				continue
			}
			if !strings.Contains(strings.ToLower(i.Label()), strings.ToLower(arg)) {
				continue
			}
			fmt.Fprintf(a.Out, "%s · %s · %s\n", i.Label(), i.Deadline(), i.Source)
			n++
		}
		if n == 0 {
			fmt.Fprintln(a.Out, "没有匹配的记忆。")
		}
		return nil
	case "/remember":
		item, err := memory.Parse(arg, a.Project, time.Now())
		if err != nil {
			return err
		}
		saved, err := s.DB.Save(ctx, item)
		if err != nil {
			return err
		}
		if saved.Status == "pending" {
			fmt.Fprintln(a.Out, "已列入待确认", saved.Label(), saved.Source)
		} else {
			fmt.Fprintf(a.Out, "当前有效 %s · %s\n", saved.Label(), saved.Deadline())
		}
	case "/confirm", "/forget":
		id, err := strconv.ParseInt(arg, 10, 64)
		if err != nil || id <= 0 {
			return errors.New("请输入有效的记忆编号")
		}
		if err = s.DB.Review(ctx, id, cmd == "/confirm"); err != nil {
			return err
		}
		if cmd == "/confirm" {
			fmt.Fprintln(a.Out, "记忆已确认。")
		} else {
			fmt.Fprintln(a.Out, "已停止召回该条记忆。原始聊天和收件箱仍保留。")
		}
	}
	if _, err := s.Sync(ctx, false); err != nil {
		return fmt.Errorf("数据库已更新，展示页同步失败：%w", err)
	}
	return nil
}
