package cli

import (
	"bytes"
	"strings"
	"testing"

	"personal-agent/internal/chat"
)

func TestEpisodeConversation(t *testing.T) {
	model := &recorder{}
	var out bytes.Buffer
	app := App{Out: &out, Session: chat.Session{Model: model, ID: "one"}}
	do := func(line string) string {
		t.Helper()
		out.Reset()
		if err := app.Execute(t.Context(), line); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	do("/project go")
	do("给老王写事务方案")
	do("与本次无关的讨论")
	msg := do("/episodes 老王 事务")
	if !strings.Contains(msg, "给老王写事务方案") || strings.Contains(msg, "无关") || len(model.requests) != 2 {
		t.Fatal(msg)
	}
	_, tail, _ := strings.Cut(msg, "[")
	id, _, _ := strings.Cut(tail, "]")
	do("/project java")
	if msg := do("/resume " + id); !strings.Contains(msg, "没有匹配") || len(model.requests) != 2 {
		t.Fatal(msg)
	}
	do("另一项目的对话")
	do("/project go")
	if msg := do("/resume " + id + " | 补上重试方案"); !strings.Contains(msg, "示例回复") {
		t.Fatal(msg)
	}
	req := model.requests[3]
	if req.Question != "补上重试方案" || !strings.Contains(req.Summary, "老王") || !strings.Contains(req.Summary, "示例回复") || strings.Contains(req.Summary, "无关") || len(req.History)+len(req.Memories)+len(req.Sources) != 0 {
		t.Fatal(req)
	}
	if msg := do("继续上次的事务方案"); !strings.Contains(msg, "选择一条") || len(model.requests) != 4 {
		t.Fatal(msg)
	}
	do("我的密码不应被回顾")
	if msg := do("接着上次聊"); !strings.Contains(msg, "无法安全") || len(model.requests) != 5 {
		t.Fatal(msg)
	}
	if msg := do("上次我做了什么？"); strings.Contains(msg, "密码") || strings.Contains(msg, "另一项目") || !strings.Contains(msg, "重试方案") {
		t.Fatal(msg)
	}
	do("/reset")
	if msg := do("接着做"); !strings.Contains(msg, "没有匹配") {
		t.Fatal(msg)
	}
	do("重置后")
	if msg := do("/resume " + id); !strings.Contains(msg, "没有匹配") {
		t.Fatal(msg)
	}
}
