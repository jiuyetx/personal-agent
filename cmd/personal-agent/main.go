package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"personal-agent/internal/observe"
	"personal-agent/internal/wechat"
	"strings"
	"syscall"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/cli"
	"personal-agent/internal/knowledge"
	"personal-agent/internal/memory"
	"personal-agent/internal/postgres"
	"personal-agent/internal/screenshot"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func configDir() (string, error) {
	if dir := os.Getenv("PA_CONFIG_DIR"); dir != "" {
		if !filepath.IsAbs(dir) {
			return "", fmt.Errorf("PA_CONFIG_DIR 必须是绝对路径")
		}
		return filepath.Clean(dir), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "personal-agent"), nil
}

func run() error {
	switch os.Getenv("PA_CLOUD") {
	case "", "serve", "check":
	default:
		return fmt.Errorf("PA_CLOUD 仅支持 serve、check 或留空")
	}
	path := os.Getenv("PERSONAL_AGENT_INDEX")
	flag.StringVar(&path, "index", path, "Obsidian JSONL 索引文件（默认 ~/wiki/.knowledge/index.jsonl）")
	project := flag.String("project", "", "会话、记忆及检索项目代号")
	limit := flag.Int("limit", 5, "检索条数 1–20")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "personal-agent [选项] [chat | trace [cli|wechat|google] [stats|ID] | google help | vectors | wechat login | wechat serve | telegram serve | sync | learn week [日期] | screenshot 图片 | search 关键词 | read ID | ask '关键词 | 问题']")
		flag.PrintDefaults()
	}
	session := flag.String("session", "default", "会话名称，重启时使用相同名称")
	temporary := flag.Bool("temporary", false, "只在本进程保留聊天，不连接数据库")
	memoryDir := flag.String("memory-dir", "", "长期记忆同步目录（默认使用 Obsidian 专用子目录）")
	learningEvents := flag.String("learning-events", "", "学习事件 JSONL 文件")
	learningOwner := flag.String("learning-owner", "local", "离线事件的所有者代号")
	flag.Parse()
	if flag.Arg(0) == "google" {
		return runGoogle(flag.Args()[1:], *project)
	}
	if flag.Arg(0) == "learn" {
		return runLearningWeek(os.Stdout, flag.Args()[1:], *learningEvents, *learningOwner, *project, time.Now())
	}
	if flag.Arg(0) == "screenshot" {
		if flag.NArg() != 2 {
			return fmt.Errorf("用法 personal-agent screenshot 图片")
		}
		fields, err := screenshot.Recognize(context.Background(), flag.Arg(1))
		if err != nil {
			return err
		}
		raw, err := json.Marshal(fields)
		if err == nil {
			fmt.Printf("/mistake draft %s\n", raw)
		}
		return err
	}
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		path = filepath.Join(home, "wiki", ".knowledge", "index.jsonl")
	}
	if *project == "all" {
		*project = ""
	}
	if *limit < 1 || *limit > 20 {
		return fmt.Errorf("-limit 取值为 1–20")
	}
	ctx := context.Background()
	if !*temporary || flag.Arg(0) == "trace" {
		dir, e := configDir()
		if e != nil {
			return e
		}
		source := "cli"
		args := flag.Args()
		if flag.Arg(0) == "wechat" {
			source = "wechat"
		}
		if flag.Arg(0) == "trace" && len(args) > 1 && (args[1] == "wechat" || args[1] == "google" || args[1] == "cli") {
			source = args[1]
			args = args[1:]
		}
		ctx, e = observe.WithJournal(ctx, filepath.Join(dir, "traces", source))
		if e != nil {
			return e
		}
		if flag.Arg(0) == "trace" {
			fmt.Println(observe.Query(ctx, strings.Join(args[1:], " ")))
			return nil
		}
	}
	app := cli.App{Index: knowledge.Index{File: path}, Session: chat.Session{Model: chat.Codex{}}, Out: os.Stdout, Project: *project, Limit: *limit}
	switch flag.Arg(0) {
	case "", "chat", "sync", "wechat", "telegram", "vectors":
		if flag.Arg(0) == "wechat" || flag.Arg(0) == "telegram" {
			valid := flag.NArg() == 2 && !*temporary &&
				(flag.Arg(0) == "wechat" && (flag.Arg(1) == "login" || flag.Arg(1) == "serve") ||
					flag.Arg(0) == "telegram" && flag.Arg(1) == "serve")
			if !valid {
				return fmt.Errorf("用法 personal-agent wechat login|serve 或 telegram serve，需持久模式")
			}
			dir, e := configDir()
			if e != nil {
				return e
			}
			var stop context.CancelFunc
			ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
			defer stop()
			if flag.Arg(1) == "login" {
				return wechat.Run(ctx, dir, nil)
			}
		}
		if (flag.Arg(0) == "sync" || flag.Arg(0) == "vectors") && *temporary {
			return fmt.Errorf("临时模式不支持同步")
		}
		if flag.Arg(0) != "wechat" && flag.Arg(0) != "telegram" && flag.NArg() > 1 {
			return fmt.Errorf("请在交互提示符后输入问题")
		}
		if !*temporary {
			if strings.TrimSpace(*session) == "" || len([]rune(*session)) > 100 || strings.ContainsAny(*session, "\r\n\t") {
				return fmt.Errorf("会话名称必须为 1 到 100 个字符")
			}
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			dir, err := configDir()
			if err != nil {
				return err
			}
			fmt.Fprintln(os.Stdout, "正在连接 PostgreSQL…")
			store, err := postgres.Open(ctx, filepath.Join(dir, "postgres.json"))
			if err != nil {
				return fmt.Errorf("无法启动持久会话，可用 -temporary 临时聊天：%w", err)
			}
			defer store.Close()
			if os.Getenv("PA_CLOUD") != "" {
				if err = wechat.ConfigureEmbedding(dir, store); err != nil {
					return err
				}
			}
			if flag.Arg(0) == "vectors" {
				n, e := app.Index.Warm(ctx, store)
				if e != nil {
					return e
				}
				fmt.Println("精选笔记已索引，段落数", n)
				return nil
			}
			app.Session.Store = store
			app.Session.ID = *session
			if *memoryDir == "" {
				*memoryDir = filepath.Join(home, "wiki", "40-笔记", "Personal-Agent")
			}
			svc := memory.Start(store, *memoryDir, func(err error) { fmt.Fprintln(os.Stderr, err) })
			defer svc.Close()
			app.Session.Memory = svc
			if flag.Arg(0) == "wechat" {
				return wechat.Run(ctx, dir, &app)
			}
			if flag.Arg(0) == "telegram" {
				return wechat.RunTelegram(ctx, dir, &app)
			}
			if flag.Arg(0) == "sync" {
				return app.Execute(ctx, "/sync")
			}
		}
		return app.Run(ctx, os.Stdin)
	case "search", "read", "ask":
		if flag.NArg() < 2 {
			return fmt.Errorf("缺少关键词、ID 或问题")
		}
		return app.Execute(ctx, "/"+flag.Arg(0)+" "+strings.Join(flag.Args()[1:], " "))
	default:
		flag.Usage()
		return fmt.Errorf("未知子命令 %q", flag.Arg(0))
	}
}
