package postgres

import (
	"context"
	"crypto/rand"
	"os"
	"testing"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/memory"
)

// This opt-in test writes synthetic rows only under a unique project scope.
func TestLongTerm(t *testing.T) {
	path := os.Getenv("PA_TEST_CONFIG")
	if path == "" {
		t.Skip("requires dedicated test credentials")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	project := "memtest-" + rand.Text()[:10]
	t.Log(project)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	list := func(status string) []memory.Item {
		t.Helper()
		all, err := s.List(ctx)
		check(err)
		var rows []memory.Item
		for _, i := range all {
			if i.Scope == project && i.Status == status {
				rows = append(rows, i)
			}
		}
		return rows
	}
	// Simulate a crash after committing the turn but before notifying the worker.
	check(s.Commit(ctx, project, 0, &chat.Turn{Question: "我偏好用小例子解释", Answer: "请记住，错误信息", Project: project}))
	check(s.Drain(ctx))
	if len(list("active")) != 0 {
		t.Fatal("inferred data auto-approved")
	}
	pending := list("pending")
	if len(pending) != 1 || pending[0].Value != "我偏好用小例子解释" {
		t.Fatal(pending)
	}
	check(s.Review(ctx, pending[0].ID, true))
	check(s.Drain(ctx))
	if len(list("active")) != 1 {
		t.Fatal("job replayed")
	}
	item, err := memory.Parse("决策 数据库=Postgres", project, time.Now())
	check(err)
	one, err := s.Save(ctx, item)
	check(err)
	two, err := s.Save(ctx, item)
	check(err)
	if one.ID != two.ID {
		t.Fatal("duplicate IDs")
	}
	item.Value = "SQLite"
	item.Status = "pending"
	item.Source = "Obsidian"
	n, err := s.Import(ctx, []memory.Item{item, item})
	check(err)
	if n != 1 {
		t.Fatal(n)
	}
	pending = list("pending")
	if len(pending) != 1 || list("active")[0].Value != "Postgres" {
		t.Fatal("overwrote existing decision")
	}
	check(s.Review(ctx, pending[0].ID, true))
	if len(list("active")) != 2 || list("active")[0].Value != "SQLite" {
		t.Fatal("replacement failed")
	}
	check(s.Review(ctx, pending[0].ID, false))
	n, err = s.Import(ctx, []memory.Item{item})
	check(err)
	if n != 0 || len(list("pending")) != 0 || len(list("active")) != 1 {
		t.Fatal("forgotten item revived")
	}
	expired, err := memory.Parse("事实 过期样例=内容 | 1d", project, time.Now().AddDate(0, 0, -3))
	check(err)
	_, err = s.Save(ctx, expired)
	check(err)
	if len(list("active")) != 1 {
		t.Fatal("expired record returned")
	}
}
