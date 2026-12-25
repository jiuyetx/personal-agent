package wechat

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"personal-agent/internal/observe"
)

func TestWorkerTraceSurvivesRetries(t *testing.T) {
	ctx, err := observe.WithJournal(t.Context(), filepath.Join(t.TempDir(), "traces"))
	if err != nil {
		t.Fatal(err)
	}
	b := fixture(t)
	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sends.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		fmt.Fprint(w, `{"ret":0}`)
	}))
	defer server.Close()
	b.Account.Base = server.URL
	b.app.Session.Model = fakeModel{}
	start := observe.Start(ctx, "wechat", "", time.Now())
	b.Jobs = []job{{ID: "private", Line: "private", Trace: checkpoint(start), Created: time.Now()}}
	if err = b.save(); err != nil {
		t.Fatal(err)
	}
	b = restart(t, b)
	b.cloud = &cloud{done: make(chan response, 1)}
	ack := &reviewAck{}
	if err = b.dispatch(ctx, amqp.Delivery{Acknowledger: ack, Body: []byte("private")}); err != nil {
		t.Fatal(err)
	}
	if err = b.finish(<-b.cloud.done); err != nil || !ack.acked {
		t.Fatal(err)
	}
	for i := range 2 {
		b = restart(t, b)
		if err = b.flush(ctx, time.Now().Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	s := observe.Query(ctx, observe.TraceID(start))
	if !strings.Contains(s, "状态 200") || !strings.Contains(s, "queue") || !strings.Contains(s, "model") || strings.Count(s, "delivery") != 2 || strings.Contains(s, "private") {
		t.Fatal(s)
	}
	if !strings.Contains(observe.Query(ctx, "stats"), "最近 1 条") {
		t.Fatal("duplicate traces")
	}
}
func TestBoundTraceCommand(t *testing.T) {
	ctx, e := observe.WithJournal(t.Context(), filepath.Join(t.TempDir(), "traces"))
	if e != nil {
		t.Fatal(e)
	}
	b := fixture(t)
	m := inbound(t)
	m.Items[0].Text.Text = "/trace stats"
	m.From = "stranger"
	if e = b.accept(ctx, m); e != nil || len(b.Pending) != 0 {
		t.Fatal(e)
	}
	m.From = b.Account.Owner
	for range 2 {
		if e = b.accept(ctx, m); e != nil {
			t.Fatal(e)
		}
	}
	if len(b.Pending) != 1 || !strings.Contains(b.Pending[0].Text, "未找到") {
		t.Fatal(b.Pending)
	}
}
