// Webchat and its read-only trace viewer run as separate loopback processes.
package main

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"personal-agent/internal/webchat"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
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
			OperatorID: operator, Origin: env("WEBCHAT_ORIGIN"), ClientID: env("WEBCHAT_GITHUB_ID"), ClientSecret: env("WEBCHAT_GITHUB_SECRET"),
			DatabaseURL: env("WEBCHAT_DATABASE_URL"), Key: key, Model: env("WEBCHAT_MODEL"),
			OllamaURL: env("WEBCHAT_OLLAMA_URL"), TraceDir: env("WEBCHAT_TRACE_DIR"),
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
