package memory

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const Inbox = "记忆收件箱.md"
const View = "长期记忆.md"
const template = `---
title: Personal Agent 记忆收件箱
type: note
project: agent
created: %s
---

# 记忆收件箱

[[40-笔记/Personal-Agent/长期记忆|查看当前记忆]] · [[00-首页|知识库首页]]

在文末新增一行，格式为 **- 类型 | 范围 | 主题 | 内容**。范围填 global 或项目代号。项目决策必须指定项目。
以下示例以引用符开头，复制时去掉引用符。

> - 偏好 | global | 讲解方式 | 先给例子，再讲原理
> - 决策 | agent | 开发语言 | Go

在终端运行 /sync 导入候选，用 /pending 查看，再用 /confirm 编号 使其生效。修改内容后重新同步即可提出更新。删除本页的一行不会删除数据库里的记录。不要填写敏感信息。

## 待导入
`

func Fingerprint(i Item) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join([]string{i.Kind, i.Scope, i.Topic, i.Value}, "\x00"))))
}

func readInbox(path string) ([]Item, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var items []Item
	for n, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "- ") {
			continue
		}
		f := strings.Split(strings.TrimPrefix(line, "- "), "|")
		if len(f) != 4 {
			return nil, fmt.Errorf("记忆收件箱第 %d 行应有四列", n+1)
		}
		for j := range f {
			f[j] = strings.TrimSpace(f[j])
		}
		item := Item{Kind: f[0], Scope: f[1], Topic: strings.ToLower(strings.Join(strings.Fields(f[2]), " ")), Value: f[3], Source: "Obsidian", Status: "pending"}
		if err := item.Validate(); err != nil {
			return nil, fmt.Errorf("记忆收件箱第 %d 行：%w", n+1, err)
		}
		items = append(items, item)
	}
	return items, nil
}

func render(items []Item) string {
	var b strings.Builder
	b.WriteString("---\ntitle: Personal Agent 长期记忆\ntype: note\nproject: agent\n---\n\n# 长期记忆\n\n[[40-笔记/Personal-Agent/记忆收件箱|添加或更正记忆]] · [[00-首页|知识库首页]]\n\n此页由 personal-agent 生成。手改会暂停覆盖。只有已确认且未过期的记忆会参与普通对话。下次启动或运行 /sync 时更新。\n")
	for _, group := range []struct{ status, title string }{{"active", "当前有效"}, {"pending", "等待确认"}} {
		fmt.Fprintf(&b, "\n## %s\n\n", group.title)
		count := 0
		for _, i := range items {
			if i.Status != group.status {
				continue
			}
			fmt.Fprintf(&b, "- %s　·　%s　·　%s\n", i.Label(), i.Deadline(), i.Source)
			count++
		}
		if count == 0 {
			b.WriteString("暂无记录。\n")
		}
	}
	body := b.String()
	return body + fmt.Sprintf("\n<!-- personal-agent %x -->\n", sha256.Sum256([]byte(body)))
}

func export(dir, content string) error {
	path := filepath.Join(dir, View)
	old, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if string(old) == content {
		return nil
	}
	if err == nil {
		body, _, found := strings.Cut(string(old), "\n<!-- personal-agent ")
		if !found || string(old) != body+fmt.Sprintf("\n<!-- personal-agent %x -->\n", sha256.Sum256([]byte(body))) {
			return errors.New("长期记忆.md 有手动修改，已保留。请先另存改动，再移走该文件并运行 /sync")
		}
	}
	tmp, err := os.CreateTemp(dir, ".agent-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.WriteString(content); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if old == nil {
		return os.Link(tmp.Name(), path)
	}
	current, err := os.ReadFile(path)
	if err != nil || string(current) != string(old) {
		return errors.New("同步时文件发生变化，已停止覆盖")
	}
	return os.Rename(tmp.Name(), path)
}

// Serialize local writers, and always get a fresh DB snapshot after acquiring the lock.
func (s *Service) Sync(ctx context.Context, importInbox bool) (int, error) {
	dir := s.Dir
	if err := os.MkdirAll(dir, 0700); err != nil {
		return 0, err
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return 0, errors.New("记忆目录不可用或为符号链接")
	}
	lock, err := os.Open(dir)
	if err != nil {
		return 0, err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return 0, errors.New("另一个进程正在同步，请稍后运行 /sync")
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	for _, name := range []string{Inbox, View} {
		if f, err := os.Lstat(filepath.Join(dir, name)); err == nil && !f.Mode().IsRegular() {
			return 0, errors.New("只允许同步普通 Markdown 文件")
		}
	}
	file := filepath.Join(dir, Inbox)
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		_, err = fmt.Fprintf(f, template, time.Now().Format("2006-01-02"))
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			return 0, errors.New("创建记忆收件箱失败")
		}
	} else if !os.IsExist(err) {
		return 0, err
	}
	count := 0
	if importInbox {
		inputs, err := readInbox(file)
		if err != nil {
			return 0, err
		}
		count, err = s.DB.Import(ctx, inputs)
		if err != nil {
			return 0, err
		}
	}
	items, err := s.DB.List(ctx)
	if err != nil {
		return count, err
	}
	return count, export(dir, render(items))
}
