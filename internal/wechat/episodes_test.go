package wechat

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/episode"
	"personal-agent/internal/knowledge"
	"personal-agent/internal/planner"
	"personal-agent/internal/postgres"
	"personal-agent/internal/workflow"
)

func sendEpisode(t *testing.T, b *bot, id int, line string, at time.Time) string {
	t.Helper()
	m := inbound(t)
	m.ID = json.RawMessage(fmt.Sprint(id))
	m.Items[0].Text.Text = line
	n := len(b.Pending)
	if err := b.acceptAt(t.Context(), m, at); err != nil {
		t.Fatal(err)
	}
	if n >= len(b.Pending) {
		return ""
	}
	return b.Pending[len(b.Pending)-1].Text
}

type episodeModel struct {
	requests []chat.Request
	fail     bool
}

func (m *episodeModel) Complete(ctx context.Context, r chat.Request) (string, error) {
	m.requests = append(m.requests, r)
	if m.fail {
		return "", chat.Offline
	}
	return "已拟好草稿", nil
}

func TestEpisodePlanAndWorkflow(t *testing.T) {
	b := fixture(t)
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, china)
	b.Project = "go"
	p := studyPlan("go", now.AddDate(0, 0, -3), 3)
	p.Status = planner.Approved
	p.Completed = map[int]time.Time{1: now.AddDate(0, 0, -1)}
	p.Moved = map[int]string{2: "abcdefabcdef"}
	foreign := studyPlan("java", now, 1)
	foreign.Title, foreign.Status = "别的项目", planner.Approved
	b.Plans = []planner.Run{p, foreign, studyPlan("go", now, 2)}
	got := sendEpisode(t, b, 1, "昨天做了什么？", now)
	if !strings.Contains(got, "当时完成 用例 1") || !strings.Contains(got, "/done "+p.ID+" 3") || strings.Contains(got, "别的项目") || strings.Contains(got, "/done "+p.ID+" 2") {
		t.Fatal(got)
	}
	b = restart(t, b)
	if got = sendEpisode(t, b, 2, "/resume p"+p.ID, now); !strings.Contains(got, "下一步") || len(b.Plans[0].Completed) != 1 {
		t.Fatal(got)
	}
	b.progressCommand("/undo "+p.ID+" 1", now)
	if got = sendEpisode(t, b, 3, "接着上次做", now); !strings.Contains(got, "/done "+p.ID+" 1") {
		t.Fatal(got)
	}
	if got = sendEpisode(t, b, 3, "接着上次做", now); got != "" {
		t.Fatal("duplicate")
	}
	b.setProject("java")
	d := b.Pending[len(b.Pending)-1]
	b.checkReview(&d, now)
	if d.Text != staleReview {
		t.Fatal("stale outbox", d)
	}
	b.setProject("go")
	b.app.Session.ID = "episode-owner"
	b.Workflows = []workflow.Run{{
		Scope: workflow.Scope{Owner: b.app.Session.ID, Project: b.Project}, ID: "abcde12345abcde12345",
		Kind: "review", Input: "事务隔离", Created: now, Updated: now, Deadline: now.Add(time.Hour),
		Status: workflow.Paused, Steps: []workflow.Step{{Finished: now}, {}},
	}}
	r := &b.Workflows[0]
	if got = sendEpisode(t, b, 4, "/resume w"+r.ID, now); !strings.Contains(got, "已暂停 1/2") || r.Status != workflow.Paused {
		t.Fatal(got)
	}
	if !strings.Contains(got, "仅支持回顾") && !strings.Contains(got, "/task resume "+r.ID) {
		t.Fatal(got)
	}
	r.Scope.Owner = "different"
	if got = sendEpisode(t, b, 5, "/episodes 事务隔离", now); strings.Contains(got, "事务隔离") {
		t.Fatal(got)
	}
}

func TestEpisodeChatRouting(t *testing.T) {
	b := fixture(t)
	m := &episodeModel{}
	b.app.Session.Model = m
	now := time.Now()
	sendEpisode(t, b, 1, "起草会议材料", now)
	got := sendEpisode(t, b, 2, "上次聊了什么？", now)
	if !strings.Contains(got, "会议材料") || len(m.requests) != 1 {
		t.Fatal(got)
	}
	got = sendEpisode(t, b, 3, "继续上次", now)
	if !strings.Contains(got, "接续 [c1-") || len(m.requests) != 2 || !strings.Contains(m.requests[1].Summary, "会议材料") {
		t.Fatal(got)
	}
	if got = sendEpisode(t, b, 4, "/resume | /remind 1m 测试", now); len(b.Tasks) != 0 || !strings.Contains(got, "接续") {
		t.Fatal(got)
	}
	sendEpisode(t, b, 5, "/reset", now)
	for _, d := range b.Pending {
		if d.Review != nil && d.Review.Episode {
			t.Fatal("queued recall survived reset")
		}
	}
}

// Run only against the disposable integration database. No external model or
// actual WeChat delivery is involved.
func TestEpisodesPostgres(t *testing.T) {
	ctx := t.Context()
	db, err := postgres.Open(ctx, learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := &episodeModel{}
	s := chat.Session{ID: "epi-integration", Project: "go", Store: db, Model: m}
	for i := 0; i < 9; i++ {
		line := fmt.Sprintf("普通消息%d", i)
		if i == 0 {
			line = "给老王的 Go 方案"
		}
		if i == 1 {
			line = "密码线索"
		}
		if _, err = s.Reply(ctx, line, nil); err != nil {
			t.Fatal(err)
		}
	}
	s = chat.Session{ID: "epi-integration", Project: "go", Store: db, Model: m}
	q, _ := episode.Parse("/resume 今天 GO 老王", time.Now())
	msg, ref, err := s.Recall(ctx, q, nil)
	if err != nil || !strings.HasPrefix(ref, "c1-") {
		t.Fatal(msg, ref, err)
	}
	msg, _, err = s.Recall(ctx, episode.Query{Words: []string{"线索"}}, nil)
	if err != nil || !strings.Contains(msg, "没有匹配") {
		t.Fatal(msg, err)
	}
	foreign := s
	foreign.ID = "other"
	if _, id, err := foreign.Recall(ctx, q, nil); err != nil || id != "" {
		t.Fatal(id, err)
	}
	m.fail = true
	if _, err = s.Continue(ctx, ref, ""); err == nil {
		t.Fatal("expected failure")
	}
	snap, err := s.Load(ctx)
	if err != nil || snap.Revision != 9 {
		t.Fatal(snap, err)
	}
	m.fail = false
	if _, err = s.Continue(ctx, ref, "修改标题"); err != nil {
		t.Fatal(err)
	}
	snap, err = s.Load(ctx)
	if err != nil || snap.Revision != 10 || !strings.Contains(snap.History[5].Question, "修改标题") {
		t.Fatal(snap, err)
	}
	if err = s.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	before := len(m.requests)
	if got, err := s.Continue(ctx, ref, ""); err != nil || !strings.Contains(got, "失效") || before != len(m.requests) {
		t.Fatal(got, err)
	}
	if msg, _, err = s.Recall(ctx, episode.Query{}, nil); err != nil || !strings.Contains(msg, "没有匹配") {
		t.Fatal(msg, err)
	}
}

func TestEpisodeRevocationAndTaskSelection(t *testing.T) {
	now := time.Now()
	b := fixture(t)
	b.Project = "demo"
	snap, err := b.app.Index.ReviewSnapshot(b.Project, now)
	if err != nil {
		t.Fatal(err)
	}
	source, ok := snap.Revision("tea-001")
	if !ok {
		t.Fatal("missing sample")
	}
	p := studyPlan(b.Project, now.Add(-time.Hour), 1)
	p.Title, p.Coach, p.Status, p.CoachSources = "茶会复盘", true, planner.Approved, []knowledge.Revision{source}
	b.Plans = []planner.Run{p}
	b.app.Session.Model = &episodeModel{}
	sendEpisode(t, b, 1, "讨论其他话题", now)
	if got := sendEpisode(t, b, 2, "继续上次的任务", now); !strings.Contains(got, p.Title) || strings.Contains(got, "其他话题") {
		t.Fatal(got)
	}
	d := b.Pending[len(b.Pending)-1]
	b.app.Index.File = ""
	b.checkReview(&d, now)
	if d.Text != staleReview {
		t.Fatal(d)
	}
	if got := sendEpisode(t, b, 3, "/resume p"+p.ID, now); strings.Contains(got, p.Title) {
		t.Fatal(got)
	}
}
