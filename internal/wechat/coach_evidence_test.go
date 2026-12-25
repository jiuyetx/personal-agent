package wechat

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/diagnosis"
	"personal-agent/internal/knowledge"
	"personal-agent/internal/planner"
	"personal-agent/internal/postgres"
	"personal-agent/internal/quiz"
	"personal-agent/internal/reviewrag"
)

func TestCoachEvidenceScopeAndExpiry(t *testing.T) {
	at := w12Day(18, 15)
	b := fixture(t)
	b.Project = "go"
	b.app.Index.File = filepath.Join(t.TempDir(), "index.ndjson")
	expires := at.Add(2 * time.Minute)
	rule := knowledge.Note{ID: "rule", Project: "go", Title: "channel", Path: "rule.md", ValidUntil: expires.Format(time.RFC3339),
		Text: "Go goroutine channel 发送如何监听取消请求？select 配合 ctx.Done()。DO_NOT_COPY"}
	other := knowledge.Note{ID: "forbidden", Project: "private", Title: "buffer", Path: "foreign.md",
		Text: "Go channel 发送时消费者退出，即使增大缓冲，写满仍会阻塞。"}
	write := func(notes ...knowledge.Note) {
		t.Helper()
		var rows strings.Builder
		for _, note := range notes {
			if err := json.NewEncoder(&rows).Encode(note); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(b.app.Index.File, []byte(rows.String()), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(rule, other)
	engine := reviewrag.Engine{Index: b.app.Index}
	plan := diagnosis.Recommend(45, nil, []diagnosis.Attempt{{ID: "012345abcdef", Topic: "go", Key: "retest-go-cancel", Version: "1", Decision: quiz.Fail}}, true)
	guard := &reviewCitationGuard{Project: b.Project}
	reply, steps := studyMaterials(t.Context(), engine, b.Project, at, &plan, guard)
	if len(steps) != 2 || steps[0].Name != "notes" || steps[0].Outcome != "partial" ||
		len(steps[0].Evidence) != 1 || steps[0].Evidence[0] != "rule" || steps[1].Name != "notes_retry" {
		t.Fatal(steps)
	}
	step := steps[1]
	w11Expect(t, reply, "原理 [rule]", "反例证据不足")
	if strings.Contains(reply, "forbidden") || strings.Contains(reply, "DO_NOT_COPY") || !plan.HasPrinciple ||
		plan.HasCounterexample || len(guard.Sources) != 1 || len(step.Evidence) != 1 || step.Evidence[0] != "rule" {
		t.Fatal(reply, step, plan)
	}
	if strings.Count(plan.Display(), "用原理笔记核对推理") != 2 {
		t.Fatal(plan.Display())
	}
	for _, mutate := range []string{"version", "revoked", "expired", "moved", "removed"} {
		t.Run(mutate, func(t *testing.T) {
			n, now := rule, at
			switch mutate {
			case "version":
				n.Version = "2"
			case "revoked":
				n.Revoked = true
			case "expired":
				now = expires
			case "moved":
				n.Project = "other"
			}
			if mutate == "removed" {
				write(other)
			} else {
				write(n, other)
			}
			d := delivery{Review: guard, Text: reply}
			b.checkReview(&d, now)
			if d.Text != staleReview || d.Review != nil || b.coachSourcesCurrent(&planner.Run{Project: "go", CoachSources: guard.Sources}, now) {
				t.Fatal("invalid citation still active", d)
			}
		})
	}
	write(rule, other)
	for _, tc := range []struct {
		name, version, status string
	}{
		{"no attempt", "", "skipped"}, {"unknown version", "2", "skipped"}, {"canceled", "1", "canceled"}, {"expired", "1", "empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			now := at
			if tc.name == "canceled" {
				cancel()
			}
			if tc.name == "expired" {
				now = expires
			}
			var attempts []diagnosis.Attempt
			if tc.version != "" {
				attempts = []diagnosis.Attempt{{ID: "012345abcdef", Topic: "go", Key: "go-cancel", Version: tc.version, Decision: quiz.Fail}}
			}
			r := diagnosis.Recommend(45, nil, attempts, true)
			g := &reviewCitationGuard{Project: b.Project}
			reply, steps := studyMaterials(ctx, engine, b.Project, now, &r, g)
			step := steps[len(steps)-1]
			if step.Outcome != tc.status || len(g.Sources) != 0 || strings.Contains(reply, "[") || r.HasPrinciple || r.HasCounterexample {
				t.Fatal(step, reply, g.Sources)
			}
		})
	}
}

func TestCoachEvidencePostgres(t *testing.T) {
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := newW12Trial(t, db, w12Scenario{ID: "coach-evidence", Profile: "fail"})
	at := w12Day(18, 15)
	before := e.counts(at)
	send := func(line, want string) string {
		t.Helper()
		return e.mustSend(line, at, want)
	}
	// Only the verified source IDs may reach the suggestion, and only
	// plan actions can be archived. The full note never leaves retrieval.
	reply := send("/coach 45", "原理 [w12-cancel-rule]")
	w11Expect(t, reply, "反例 [w12-cancel-counter]", e.answerID)
	if strings.Count(reply, "共 45 分钟") != 2 || strings.Count(reply, "对照原理笔记解释反例") != 2 ||
		strings.Contains(reply, "FOREIGN_W12_ONLY") || strings.Contains(reply, "ctx.Done()") {
		t.Fatal(reply)
	}
	e.fault("reload", at)
	p := e.b.CoachProposals["go"]
	for _, r := range p.Options {
		if len(r.CoachSources) != 2 || strings.Contains(r.Document.Text(), "w12-cancel-") || !r.Document.Valid() {
			t.Fatal(r)
		}
	}
	trace := e.b.CoachTraces["go"]
	if trace.RunID != p.Options[0].ID || len(trace.Steps) < 4 || len(trace.Steps) > 5 || len(trace.Steps[1].Evidence) != 1 ||
		trace.Steps[1].Evidence[0] != e.answerID || trace.Steps[2].Name != "notes" ||
		len(trace.Steps) == 5 && trace.Steps[3].Name != "notes_retry" ||
		len(trace.Steps[len(trace.Steps)-2].Evidence) != 2 || trace.Steps[len(trace.Steps)-1].Name != "schedule" {
		t.Fatal(trace)
	}
	pending := e.b.Pending[len(e.b.Pending)-1]
	e.notes[0].Version = "new"
	e.writeIndex(at)
	e.b.checkReview(&pending, at)
	if pending.Text != staleReview {
		t.Fatal("queued recommendation survived a version change")
	}
	send("/coach choose $draft a", staleReview)
	if e.counts(at) != before {
		t.Fatal("selected changed evidence")
	}
	send("/coach 45", "[w12-cancel-rule]")
	chosen := send("/coach choose $draft b", "待确认")
	if strings.Contains(chosen, "w12-cancel-") || strings.Contains(chosen, "ctx.Done()") {
		t.Fatal(chosen)
	}
	before = e.counts(at)
	e.fault("reload", at)
	for i := range e.notes {
		e.notes[i].Revoked = true
	}
	e.writeIndex(at)
	send("/approve $draft track", staleReview)
	if e.counts(at) != before {
		t.Fatal("approved after revocation")
	}
	reply = send("/coach 45", "暂无足够的复习证据")
	if strings.Contains(reply, "w12-cancel-") || strings.Contains(reply, "对照原理笔记") || strings.Count(reply, "共 45 分钟") != 2 {
		t.Fatal(reply)
	}
	send("/coach choose $draft a", "待确认")
	send("/approve $draft track", "已确认")
}
