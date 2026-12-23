// Replay an actual historical retrieval failure with a synthetic note.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"personal-agent/internal/chat"
	"personal-agent/internal/cli"
	"personal-agent/internal/knowledge"
)

const (
	noteID   = "archive-a"
	first    = "LARCH-41"
	second   = "MAPLE-83"
	question = "Zip64 归档校验的开始标记和合并回执标记分别是什么？"
)

type event struct {
	Stage     string `json:"stage"`
	Source    string `json:"source"`
	Runes     int    `json:"runes"`
	HasFirst  bool   `json:"has_first"`
	HasSecond bool   `json:"has_second"`
}

type recorder struct {
	events []event
	live   bool
}

func measure(stage, id, text string) event {
	return event{stage, id, utf8.RuneCountInString(text), strings.Contains(text, first), strings.Contains(text, second)}
}

func (r *recorder) Complete(ctx context.Context, req chat.Request) (string, error) {
	for _, src := range req.Sources {
		r.events = append(r.events, measure("model_input", src.ID, src.Snippet))
	}
	if !r.live {
		return "已捕获证据 [" + noteID + "]", nil
	}
	raw, err := json.Marshal(map[string]any{
		"model": "qwen3.6:35b", "stream": false, "think": false,
		"messages": []map[string]string{
			{"role": "system", "content": "仅依据资料回答问题。分别输出开始标记与合并回执标记。缺失项写未知。引用原始编号 [archive-a]。"},
			{"role": "user", "content": req.Question + "\n资料 [" + req.Sources[0].ID + "] " + req.Sources[0].Snippet},
		},
		"options": map[string]int{"temperature": 0, "num_predict": 160, "num_ctx": 16384},
	})
	if err != nil {
		return "", err
	}
	httpReq, err := http.NewRequestWithContext(ctx, "POST", "http://127.0.0.1:11434/api/chat", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	res, err := chat.PrivateClient().Do(httpReq)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	var payload struct {
		Message struct{ Content string }
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&payload) != nil {
		return "", fmt.Errorf("local Ollama replay failed with HTTP %d", res.StatusCode)
	}
	answer := payload.Message.Content
	r.events = append(r.events, measure("model_output", noteID, answer))
	return answer, nil
}

func replay(live bool) error {
	dir, err := os.MkdirTemp("", "pa-trace-")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "fixture.ndjson")
	defer os.Remove(dir)
	defer os.Remove(path)
	note := knowledge.Note{
		ID: noteID, Project: "alpha", Title: "Zip64 归档校验 合并回执", Path: "fixture/archive-a.md",
		Text: "归档校验的开始标记为 " + first + "。" +
			strings.Repeat("此段用于描述过程。", 52) + "合并回执标记为 " + second + "。",
	}
	raw, err := json.Marshal(note)
	if err != nil {
		return err
	}
	if err = os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
		return err
	}
	var out strings.Builder
	model := &recorder{live: live}
	app := cli.App{Project: "alpha", Index: knowledge.Index{File: path}, Out: &out, Session: chat.Session{Model: model}}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if err = app.Execute(ctx, "/agent "+question); err != nil {
		return err
	}
	if len(model.events) == 0 {
		return fmt.Errorf("no model input captured")
	}
	for _, e := range model.events {
		if err := json.NewEncoder(os.Stdout).Encode(e); err != nil {
			return err
		}
	}
	return nil
}

func main() {
	live := flag.Bool("ollama", false, "replay also through local Ollama")
	flag.Parse()
	if err := replay(*live); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
