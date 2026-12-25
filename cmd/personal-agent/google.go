package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"personal-agent/internal/google"
	"personal-agent/internal/observe"
	"personal-agent/internal/postgres"
	"personal-agent/internal/wechat"
)

func runGoogle(args []string, project string) error {
	if len(args) == 0 || args[0] == "help" {
		fmt.Println("personal-agent google setup 客户端文件 邮箱 [回调地址]\npersonal-agent google listen 启动独立回调接收器\npersonal-agent google 后追加以下命令，省略 /google 或开头的斜线。\n" + google.Help)
		return nil
	}
	dir, err := configDir()
	if err != nil {
		return err
	}
	if args[0] == "setup" {
		if len(args) < 3 || len(args) > 4 {
			return errors.New("用法 personal-agent google setup 客户端文件 邮箱 [回调地址]")
		}
		if err = google.Setup(dir, args[1], args[2], strings.Join(args[3:], "")); err != nil {
			return err
		}
		fmt.Println("个人 Google 配置已创建。启动微信服务或 google listen 后，用 google connect read 进行授权。")
		return nil
	}
	owner, err := wechat.GoogleOwner(dir)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	db, err := postgres.Open(ctx, filepath.Join(dir, "postgres.json"))
	if err != nil {
		return err
	}
	defer db.Close()
	svc, err := google.Open(dir, owner, db, nil)
	if err != nil {
		return err
	}
	if svc == nil {
		return errors.New("个人 Google 尚未配置，请检查 google.json")
	}
	if args[0] == "listen" {
		stop, err := svc.Listen(ctx)
		if err != nil {
			return err
		}
		defer stop()
		fmt.Println("Google 回调已就绪，Ctrl+C 停止。")
		<-ctx.Done()
		return nil
	}
	if project == "all" {
		project = ""
	}
	if args[0] == "gmail" && len(args) > 1 && args[1] == "interview" && len(args) > 6 {
		return errors.New("prep 联动仅在绑定的微信私聊中使用")
	}
	line := "/google " + strings.Join(args, " ")
	if args[0] == "gmail" || args[0] == "calendar" {
		line = "/" + strings.Join(args, " ")
	}
	ctx, stop := context.WithTimeout(ctx, 90*time.Second)
	defer stop()
	ctx, err = observe.WithJournal(ctx, filepath.Join(dir, "traces", "google"))
	if err != nil {
		return err
	}
	resp := svc.Execute(ctx, project, line, nil)
	if resp.Failed {
		return errors.New(resp.Text)
	}
	fmt.Println(resp.Text)
	return nil
}
