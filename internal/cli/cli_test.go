package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"personal-agent/internal/chat"
	"personal-agent/internal/knowledge"
)

type recorder struct{ requests []chat.Request }

func (f *recorder) Complete(ctx context.Context, r chat.Request) (string, error) {
	f.requests = append(f.requests, r)
	return "示例回复", nil
}

func TestLocalAndRemoteBoundary(t *testing.T) {
	m := &recorder{}
	var output bytes.Buffer
	app := App{Out: &output, Index: knowledge.Index{File: "../../testdata/sample.ndjson"}, Session: chat.Session{Model: m}, Limit: 5}
	input := strings.NewReader("/project java\n/search 归档\n/read zip-001\n/ask 茶会\n/read tea-001\n/unknown\n/project all\n/ask 茶会 | 在哪里？\n普通消息\n/quit\n不应发送\n")
	if err := app.Run(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	if len(m.requests) != 2 || len(m.requests[0].Sources) != 1 || m.requests[0].Sources[0].ID != "tea-001" || m.requests[0].Question != "在哪里？" || len(m.requests[1].Sources) != 0 {
		t.Fatalf("%+v", m.requests)
	}
	for _, want := range []string{"EOF", "没有匹配记录", "不在当前项目", "未知命令", "示例回复"} {
		if !strings.Contains(output.String(), want) {
			t.Fatal(output.String())
		}
	}
}

type cited string

func (c cited) Complete(_ context.Context, r chat.Request) (string, error) {
	if len(r.Sources) == 0 || len(r.History) > 0 || len(r.Memories) > 0 {
		panic("unexpected context")
	}
	return string(c), nil
}
func TestResearch(t *testing.T) {
	for _, answer := range []string{"松树厅 [tea-001]", "虚构地点 [missing]", "虚构地点"} {
		var out bytes.Buffer
		app := App{Out: &out, Index: knowledge.Index{File: "../../testdata/sample.ndjson"}, Session: chat.Session{Model: cited(answer)}}
		if e := app.Execute(t.Context(), "/agent 下次茶会在哪里？"); e != nil {
			t.Fatal(e)
		}
		if strings.Contains(out.String(), "虚构地点") || !strings.Contains(out.String(), "tea-001") || strings.HasPrefix(answer, "松树厅") && !strings.Contains(out.String(), "松树厅") {
			t.Fatal(out.String())
		}
	}
}
