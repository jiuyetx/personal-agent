// Webchat and its read-only trace viewer run as separate loopback processes.
package main

import (
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"personal-agent/internal/webchat"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) == 2 && os.Args[1] == "release-compatibility" {
		fmt.Println("webchat-atomic-interest-v1")
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		if err := migrate(ctx, os.Args[2:]); err != nil {
			log.Fatal("webchat migrate failed: ", err)
		}
		return
	}
	env := os.Getenv
	var h http.Handler
	var err error
	addr := "127.0.0.1:8788"
	switch {
	case len(os.Args) == 2 && os.Args[1] == "traces":
		addr = "127.0.0.1:8789"
		h, err = webchat.Viewer(env("WEBCHAT_TRACE_DIR"), env("WEBCHAT_TRACE_PASSWORD"))
	case len(os.Args) == 1:
		var operator int64
		if v := env("WEBCHAT_OPERATOR_ID"); v != "" {
			operator, err = strconv.ParseInt(v, 10, 64)
			if err != nil || operator <= 0 {
				log.Fatal("invalid WEBCHAT_OPERATOR_ID")
			}
		}
		key, decodeErr := base64.StdEncoding.DecodeString(env("WEBCHAT_DATA_KEY"))
		if decodeErr != nil {
			log.Fatal("invalid WEBCHAT_DATA_KEY")
		}
		startup, cancel := context.WithTimeout(ctx, 10*time.Second)
		var closeDB func()
		h, closeDB, err = webchat.Open(startup, webchat.Config{
			GoogleClientID: env("WEBCHAT_GOOGLE_CLIENT_ID"), GoogleSecret: env("WEBCHAT_GOOGLE_CLIENT_SECRET"),
			GoogleLoginID: env("WEBCHAT_GOOGLE_LOGIN_CLIENT_ID"), GoogleLoginSecret: env("WEBCHAT_GOOGLE_LOGIN_CLIENT_SECRET"),
			AppleLoginID: env("WEBCHAT_APPLE_CLIENT_ID"), AppleLoginSecret: env("WEBCHAT_APPLE_CLIENT_SECRET"),
			OperatorID: operator, Origin: env("WEBCHAT_ORIGIN"), ClientID: env("WEBCHAT_GITHUB_ID"), ClientSecret: env("WEBCHAT_GITHUB_SECRET"),
			DatabaseURL: env("WEBCHAT_DATABASE_URL"), Key: key, Model: env("WEBCHAT_MODEL"),
			OllamaURL: env("WEBCHAT_OLLAMA_URL"), TraceDir: env("WEBCHAT_TRACE_DIR"),
			BarkDeviceKey: env("WEBCHAT_BARK_DEVICE_KEY"), BarkServer: env("WEBCHAT_BARK_SERVER"),
			BarkGroup: env("WEBCHAT_BARK_GROUP"), BarkURL: env("WEBCHAT_BARK_URL"), BarkOwner: env("WEBCHAT_BARK_OWNER_ID"),
		})
		cancel()
		if err == nil {
			defer closeDB()
		}
	default:
		log.Fatal("usage: webchat [traces]")
	}
	if err != nil {
		log.Fatal("webchat startup failed, check configuration, role, schema and directory permissions")
	}
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 105 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
		ErrorLog: log.New(io.Discard, "", 0)}
	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		drain, cancel := context.WithTimeout(context.Background(), 100*time.Second)
		defer cancel()
		_ = srv.Shutdown(drain)
		close(done)
	}()
	log.Print("listening on ", addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal("server failed")
	}
	<-done
}

// migrate applies the embedded schema as the postgres OS user over the local
// peer-authenticated socket. pa-release invokes it before restarting the
// service; the application role intentionally has no DDL rights.
func migrate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	db := fs.String("db", "", "webchat database name")
	socket := fs.String("socket", "/var/run/postgresql", "postgres unix socket directory")
	port := fs.Int("port", 5432, "local PostgreSQL cluster port")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || !filepath.IsAbs(*socket) ||
		!regexp.MustCompile(`^pa_webchat(_[a-z0-9]+)?$`).MatchString(*db) || *port < 1 || *port > 65535 {
		return errors.New("usage: webchat migrate --db NAME [--socket DIR] [--port PORT]")
	}
	cfg, err := pgx.ParseConfig("user=postgres host=/var/run/postgresql dbname=postgres sslmode=disable")
	if err != nil {
		return err
	}
	cfg.Database, cfg.Host, cfg.Port = *db, *socket, uint16(*port)
	cfg.Fallbacks = nil
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	// The receiver stops the service before migration. Refuse to proceed if
	// any other runtime connection still exists; operators must also prevent
	// new external clients from connecting during the maintenance window.
	var writers bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM pg_stat_activity
		WHERE datname=current_database() AND usename='pa_webchat' AND pid<>pg_backend_pid()
	)`).Scan(&writers); err != nil {
		return err
	}
	if writers {
		return errors.New("webchat runtime connections remain")
	}
	// The service is stopped, but another client could still reconnect while
	// the implicit migration transaction is open. Revoke CONNECT for the whole
	// window and restore the original grants if the batch fails. Successful
	// migrations own the final privilege state (PUBLIC stays revoked).
	var hadPublic, hadRole bool
	if err := conn.QueryRow(ctx, `SELECT CASE WHEN datacl IS NULL THEN true
		ELSE EXISTS (SELECT 1 FROM aclexplode(datacl) a WHERE a.grantee=0 AND a.privilege_type='CONNECT') END,
		has_database_privilege('pa_webchat', current_database(), 'CONNECT')
		FROM pg_database WHERE datname=current_database()`).Scan(&hadPublic, &hadRole); err != nil {
		return err
	}
	dbIdent := fmt.Sprintf("%q", *db)
	for _, stmt := range []string{
		fmt.Sprintf("REVOKE CONNECT ON DATABASE %s FROM PUBLIC", dbIdent),
		fmt.Sprintf("REVOKE CONNECT ON DATABASE %s FROM pa_webchat", dbIdent),
	} {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	err = webchat.ApplyMigrations(ctx, conn)
	if err != nil {
		restore, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if hadPublic {
			_, _ = conn.Exec(restore, fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO PUBLIC", dbIdent))
		}
		if hadRole {
			_, _ = conn.Exec(restore, fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO pa_webchat", dbIdent))
		}
		return err
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO pa_webchat", dbIdent)); err != nil {
		return err
	}
	fmt.Println("webchat migrations applied")
	return nil
}
