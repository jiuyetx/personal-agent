package main

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"personal-agent/internal/chat"
	"personal-agent/internal/episode"
)

func TestEpisodeLive(t *testing.T) {
	if os.Getenv("PA_EPISODE_LIVE") != "1" {
		t.Skip("requires local Ollama Qwen")
	}
	cfg := config{Peer: "127.0.0.1", Key: "test-only", Model: "qwen3.6:35b"}
	gate := httptest.NewServer(handler(cfg, "http://127.0.0.1:11434"))
	defer gate.Close()
	s := chat.Session{Model: chat.Bridge{URL: gate.URL, Key: cfg.Key}}
	ctx := t.Context()
	if _, err := s.Reply(ctx, "茶会选在松树厅，准备蓝色杯子。请用一句话复述。", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reply(ctx, "读书会选在竹林厅，准备绿色椅子。请用一句话复述。", nil); err != nil {
		t.Fatal(err)
	}
	_, ref, err := s.Recall(ctx, episode.Query{Resume: true, Words: []string{"茶会"}}, nil)
	if err != nil || ref == "" {
		t.Fatal(ref, err)
	}
	if _, err = s.Continue(ctx, ref, "把原活动写成一条简短通知，写明地点和需要准备的物品。"); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Load(ctx)
	if err != nil || len(snap.History) != 3 {
		t.Fatal(err)
	}
	got := snap.History[2].Answer
	if !strings.Contains(got, "松树厅") || !strings.Contains(got, "蓝色") || !strings.Contains(got, "杯") || strings.Contains(got, "竹林厅") || strings.Contains(got, "绿色") {
		t.Fatalf("incorrect continuation: %s", got)
	}
	t.Log(got)
}
