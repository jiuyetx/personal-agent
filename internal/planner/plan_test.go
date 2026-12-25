package planner

import (
	"context"
	"testing"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/knowledge"
)

type model func(chat.Request) string

func (m model) Complete(_ context.Context, r chat.Request) (string, error) { return m(r), nil }
func TestRejectUnregisteredOrMalformed(t *testing.T) {
	for _, value := range []string{`{"tool":"archive","query":"go"}`, `{"tool":"search_notes","query":"go","path":"file"}`, `{}{}`} {
		e := Engine{Owner: "fixture", Model: model(func(chat.Request) string { return value })}
		run, err := e.Build(t.Context(), "", "明天计划", time.Now())
		if err == nil || run.Status != Failed || len(run.Trace) > 0 {
			t.Fatal(run)
		}
	}
}
func TestOutlineCannotChooseWrites(t *testing.T) {
	for _, value := range []string{`{"title":"A","steps":[{"task":"go","minutes":20}],"archive":true}`, `{"title":"A","steps":[{"task":"go","minutes":0}]}`, `{"title":"A","steps":[{"task":"go\n/approve 2","minutes":20}]}`} {
		e := Engine{Owner: "fixture", Index: knowledge.Index{File: "../../testdata/sample.ndjson"}, Model: model(func(r chat.Request) string {
			if r.Stage == "choose" {
				return `{"tool":"search_notes","query":"茶会"}`
			}
			return value
		})}
		run, err := e.Build(t.Context(), "", "明天计划", time.Now())
		if err == nil || run.Status != Failed || run.Archive != "" || run.ReminderID != 0 {
			t.Fatal(run)
		}
	}
}
