package wechat

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/google"
	"personal-agent/internal/observe"
)

type googleDB struct {
	data []byte
	rev  int64
}

func (d *googleDB) GoogleLoad(context.Context, string) ([]byte, int64, error) {
	return d.data, d.rev, nil
}
func (d *googleDB) GoogleSave(_ context.Context, _ string, _ int64, raw []byte) error {
	d.data = raw
	d.rev++
	return nil
}
func (d *googleDB) GoogleAudit(context.Context, string, string, string, string, int64) error {
	return nil
}
func (d *googleDB) GoogleTransition(ctx context.Context, owner string, rev int64, raw []byte, _ google.Event) error {
	return d.GoogleSave(ctx, owner, rev, raw)
}

func TestGooglePrivateQueue(t *testing.T) {
	b := fixture(t)
	dir := filepath.Dir(b.file)
	path := filepath.Join(dir, "client.json")
	if err := os.WriteFile(path, []byte(`{"web":{"client_id":"unit","client_secret":"synthetic","redirect_uris":["http://127.0.0.1:18763/integrations/google/callback"]}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := google.Setup(dir, path, "user@example.org", ""); err != nil {
		t.Fatal(err)
	}
	if err := google.Setup(dir, path, "user@example.org", ""); err == nil {
		t.Fatal("overwrote existing key")
	}
	db := &googleDB{}
	svc, err := google.Open(dir, "wx", db, nil)
	if err != nil {
		t.Fatal(err)
	}
	b.googleWorker = googleWorker{service: svc, done: make(chan googleResult, 1)}
	ctx, err := observe.WithJournal(t.Context(), filepath.Join(dir, "traces"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	m := inbound(t)
	m.Items[0].Text.Text = "/google connect read"
	m.Group = "group"
	if e := b.accept(ctx, m); e != nil || len(b.GoogleJobs) > 0 {
		t.Fatal("bound group message accepted")
	}
	m.Group = ""
	for range 2 {
		if e := b.accept(ctx, m); e != nil {
			t.Fatal(e)
		}
	}
	if len(b.GoogleJobs) != 1 || len(b.Jobs) != 0 {
		t.Fatal("bad request routing")
	}
	raw, _ := b.state.databaseJSON()
	if strings.Contains(string(raw), "connect read") {
		t.Fatal("plain queue input")
	}
	traceID := b.GoogleJobs[0].Trace.ID
	worker := b.googleWorker
	b = restart(t, b)
	b.googleWorker = worker
	b.googleNext(ctx, now)
	select {
	case v := <-b.googleWorker.done:
		if err := b.googleFinish(ctx, v); err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("worker timeout")
	}
	if len(b.GoogleJobs) > 0 || len(b.Pending) != 1 {
		t.Fatal("outbox missing")
	}
	d := &b.Pending[0]
	if d.Trace == nil || d.Trace.ID != traceID {
		t.Fatal("Google worker lost trace")
	}
	log := observe.Query(ctx, traceID)
	if !strings.Contains(log, "queue") || !strings.Contains(log, "google.oauth") || strings.Contains(log, "connect read") || strings.Contains(log, "accounts.google.com") {
		t.Fatal(log)
	}
	if !strings.Contains(b.googleText(ctx, d, now), "accounts.google.com") {
		t.Fatal("auth link unavailable")
	}
	raw, _ = b.state.databaseJSON()
	if strings.Contains(string(raw), "accounts.google.com") || strings.Contains(string(raw), "synthetic") {
		t.Fatal("outbox leaked")
	}
	b.Project = "other"
	if strings.Contains(b.googleText(ctx, d, now), "accounts.google.com") {
		t.Fatal("cross-project delivery")
	}
	b.Project = ""
	if strings.Contains(b.googleText(ctx, d, now.Add(time.Hour)), "accounts.google.com") {
		t.Fatal("expired delivery")
	}
	svc.Execute(ctx, "", "/google disconnect", nil)
	if strings.Contains(b.googleText(ctx, d, now), "accounts.google.com") {
		t.Fatal("revoked delivery")
	}
}
