package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type config struct {
	Local     bool   `json:"local"`
	User      string `json:"user"`
	Password  string `json:"password"`
	Database  string `json:"database"`
	SSHConfig string `json:"ssh_config"`
	SSHHost   string `json:"ssh_host"`
}

type tunnel struct {
	dir  string
	cmd  *exec.Cmd
	done chan struct{}
}

func (t *tunnel) close() {
	if t.cmd.Process != nil {
		_ = t.cmd.Process.Kill()
		<-t.done
	}
	_ = os.RemoveAll(t.dir)
}

// Use an owner-only Unix socket, one per process. No TCP port is opened on the Mac.
func start(ctx context.Context, c config) (*tunnel, error) {
	dir, err := os.MkdirTemp("/tmp", "pa-pg-")
	if err != nil {
		return nil, err
	}
	socket := filepath.Join(dir, ".s.PGSQL.5432")
	cmd := exec.Command("ssh", "-F", c.SSHConfig, "-T", "-o", "ExitOnForwardFailure=yes",
		"-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-L", socket+":127.0.0.1:5432", c.SSHHost, "cat >/dev/null")
	// Isolate SSH from terminal Ctrl+C. The pipe reaches EOF even if the app dies.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if _, err := cmd.StdinPipe(); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	t := &tunnel{dir: dir, cmd: cmd, done: make(chan struct{})}
	if err := cmd.Start(); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	go func() { _ = cmd.Wait(); close(t.done) }()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			t.close()
			return nil, fmt.Errorf("建立 SSH 隧道超时：%w", ctx.Err())
		case <-t.done:
			t.close()
			return nil, errors.New("SSH 隧道退出，请检查中继、Tailscale 路由及主机密钥")
		case <-ticker.C:
			if fi, err := os.Stat(socket); err == nil && fi.Mode()&os.ModeSocket != 0 {
				return t, nil
			}
		}
	}
}

func Open(ctx context.Context, path string) (*Store, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("数据库配置必须是仅自己可访问的普通文件（chmod 600）")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c config
	if json.Unmarshal(data, &c) != nil || c.User == "" || c.Database == "" || c.Password == "" || !c.Local && (c.SSHHost == "" || strings.HasPrefix(c.SSHHost, "-") || !filepath.IsAbs(c.SSHConfig)) {
		return nil, errors.New("数据库配置无效，请核对 postgres.json")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cfg, err := pgxpool.ParseConfig("host=/tmp port=5432 sslmode=disable connect_timeout=6 application_name=personal-agent")
	if err != nil {
		return nil, errors.New("无法初始化 PostgreSQL 配置")
	}
	var t *tunnel
	if c.Local {
		cfg.ConnConfig.Host = "127.0.0.1"
	} else {
		t, err = start(ctx, c)
		if err != nil {
			return nil, err
		}
		cfg.ConnConfig.Host = t.dir
	}
	cfg.ConnConfig.Fallbacks = nil
	cfg.ConnConfig.User = c.User
	cfg.ConnConfig.Database = c.Database
	cfg.ConnConfig.Password = c.Password
	cfg.MaxConns = 3
	cfg.MaxConnIdleTime = 5 * time.Minute
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		if t != nil {
			t.close()
		}
		return nil, errors.New("创建数据库连接池失败")
	}
	s := &Store{pool: pool, tunnel: t}
	if err := pool.Ping(ctx); err != nil {
		s.Close()
		return nil, fmt.Errorf("SSH 已启动，PostgreSQL 连接检查失败：%w", err)
	}
	return s, nil
}
