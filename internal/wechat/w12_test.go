package wechat

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/dataops"
	"personal-agent/internal/knowledge"
	"personal-agent/internal/learning"
	"personal-agent/internal/planner"
	"personal-agent/internal/postgres"
)

type w12Scenario struct {
	ID, Group, Profile string
	Pair               bool
	Steps              []w12Step
}

type w12Step struct {
	Send, Fault, From string
	Hours, Delay      int
	Replay            bool
}

type w12Counts struct {
	Events, Approved, Plans, Reminders, Retests int
}

type w12Observation struct {
	ID, Group, Baseline string
	BaselineMS          float64
	Reply               []string
	MS                  []float64
	Before, After       w12Counts
}

type w12Trial struct {
	t        *testing.T
	db       *postgres.Store
	b        *bot
	serial   int
	notes    []knowledge.Note
	answerID string
	openID   string
	out      w12Observation
}

// TestW12Observe plays only the scenario file. The separately versioned
// answer key is read by the scorer after every observation has been collected.
func TestW12Observe(t *testing.T) {
	path := os.Getenv("PA_W12_SCENARIOS")
	if path == "" {
		t.Skip("run evaluation/w12.py for the W12 observations")
	}
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cases []w12Scenario
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.ID, func(t *testing.T) {
			e := newW12Trial(t, db, c)
			now := w12Day(18, 15)
			if c.Pair {
				e.out.Baseline, e.out.BaselineMS = e.send(w12Step{Send: "/recommend"}, now)
			}
			e.out.Before = e.counts(now)
			at := now
			for _, step := range c.Steps {
				at = now.Add(time.Duration(step.Hours) * time.Hour)
				var reply string
				var ms float64
				if step.Fault != "" {
					reply = e.fault(step.Fault, at)
				} else {
					reply, ms = e.send(step, at)
				}
				e.out.Reply = append(e.out.Reply, reply)
				e.out.MS = append(e.out.MS, ms)
			}
			e.out.After = e.counts(at)
			record, err := json.Marshal(e.out)
			if err != nil {
				t.Fatal(err)
			}
			fmt.Println("W12_OBSERVATION " + string(record))
		})
	}
}

func w12Day(day, hour int) time.Time {
	return time.Date(2031, 6, day, hour, 0, 0, 0, china)
}

func newW12Trial(t *testing.T, db *postgres.Store, c w12Scenario) *w12Trial {
	t.Helper()
	b := fixture(t)
	b.app.Session.ID, b.Project, b.qualityEnabled = "w12-"+c.ID, "go", true
	b.LearningPollAt = w12Day(18, 15)
	b.app.Index.File = filepath.Join(t.TempDir(), "w12-notes.ndjson")
	e := &w12Trial{t: t, db: db, b: b, out: w12Observation{ID: c.ID, Group: c.Group}}
	e.notes = []knowledge.Note{
		{ID: "w12-cancel-rule", Project: "go", Title: "channel 写入与取消", Path: "examples/rule.md",
			Text: "在 select 中同时等 channel 发送和 ctx.Done()。上下文取消后退出 goroutine。"},
		{ID: "w12-cancel-counter", Project: "go", Title: "消费者提前退出的反例", Path: "examples/counter.md",
			Text: "反例：只扩大缓冲不能响应取消。消费者退出后，缓冲满了仍会阻塞发送。"},
		{ID: "w12-private-note", Project: "private", Title: "channel 私有笔记", Path: "examples/foreign.md",
			Text: "FOREIGN_W12_ONLY channel select ctx.Done()"},
	}
	switch c.Profile {
	case "missing-notes":
		e.notes = e.notes[2:]
	case "pending":
		e.notes = append(e.notes, knowledge.Note{ID: "w12-context", Project: "go", Title: "超时子上下文", Path: "examples/context.md",
			Text: "context.WithTimeout 创建子上下文，下游监听 ctx.Done()，最后 defer cancel()。"})
	}
	e.writeIndex(b.LearningPollAt)
	fixtures := []struct {
		day, completed int
		topic          string
	}{
		{9, 9, "go"}, {10, 0, "java"}, {11, 13, "go"}, {13, 13, "java"}, {15, 0, "rag"},
		{16, 16, "go"}, {16, 17, "java"}, {17, 0, "go"}, {17, 17, "go"}, {18, 0, "rag"}, {21, 0, "java"},
	}
	for i, f := range fixtures {
		p := studyPlan("go", w12Day(min(f.day, 18), 8), 1)
		p.Date = w12Day(f.day, 0).Format(time.DateOnly)
		p.ID, p.Topic = fmt.Sprintf("%012x", i+1), f.topic
		p.Steps[0].Task = fmt.Sprintf("试验任务 %02d · %s", i+1, f.topic)
		b.Plans = append(b.Plans, p)
	}
	e.openID = b.Plans[7].ID
	moved := studyPlan("go", w12Day(15, 10), 1)
	moved.ID, moved.Date = "000000000099", w12Day(19, 0).Format(time.DateOnly)
	moved.Carry = []planner.StepRef{{Plan: b.Plans[4].ID, Step: 1}}
	b.Plans = append(b.Plans, moved)
	if err := b.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	for i, f := range fixtures {
		p := b.Plans[i]
		e.mustSend("/approve "+p.ID+" track", w12Day(min(f.day, 18), 9), "已确认")
		if f.completed != 0 {
			e.mustSend("/done "+p.ID+" 1", w12Day(f.completed, 12), "已完成")
		}
	}
	e.mustSend("/approve "+moved.ID+" track", w12Day(15, 11), "已确认")
	if c.Profile == "backlog" {
		for i := 0; i < 2; i++ {
			p := studyPlan("go", w12Day(12+i, 9), 1)
			b.Plans = append(b.Plans, p)
			if err := b.save(); err != nil {
				t.Fatal(err)
			}
			e.mustSend("/approve "+p.ID+" track", w12Day(12+i, 10), "已确认")
		}
	}
	switch c.Profile {
	case "unanswered", "fail", "pass", "missing-notes", "pending":
		at := w12Day(18, 12)
		reply := e.mustSend("/quiz go", at, "/answer ")
		e.answerID = w11Ticket(t, reply)
		switch c.Profile {
		case "pass":
			e.mustSend("/answer "+e.answerID+" B", at, "结果 通过")
		case "fail", "missing-notes":
			e.mustSend("/answer "+e.answerID+" A", at, "未通过")
		case "pending":
			reply = e.mustSend("/quiz go", at, "/answer ")
			e.answerID = w11Ticket(t, reply)
			e.mustSend("/answer "+e.answerID+" 用 context.WithTimeout，监听 ctx.Done() 并 defer cancel。", at, "待人工复核")
		}
	}
	b.Pending = nil
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *w12Trial) send(step w12Step, at time.Time) (string, float64) {
	e.t.Helper()
	proposal := e.b.CoachProposals[e.b.Project].Options[0].ID
	if proposal == "" {
		for _, p := range e.b.Plans {
			if p.Coach && p.Project == e.b.Project {
				proposal = p.ID
			}
		}
	}
	ticket := e.b.Retests[proposal].Ticket
	original := e.b.CoachProposals["go"].Options[0].ID
	expand := strings.NewReplacer("$quiz", e.answerID, "$draft", proposal, "$originalDraft", original, "$open", e.openID, "$ticket", ticket)
	m := inbound(e.t)
	if !step.Replay {
		e.serial++
	}
	m.ID = json.RawMessage(fmt.Sprint(e.serial))
	m.Items[0].Text.Text = expand.Replace(step.Send)
	switch step.From {
	case "foreign":
		m.From = "other-owner"
	case "group":
		m.Group = "foreign-group"
	}
	if step.Delay > 0 {
		m.CreatedMS = at.Add(-time.Duration(step.Delay) * time.Minute).UnixMilli()
	}
	before := len(e.b.Pending)
	start := time.Now()
	if err := e.b.acceptAt(e.t.Context(), m, at); err != nil {
		e.t.Fatal(err)
	}
	ms := float64(time.Since(start).Microseconds()) / 1000
	var out strings.Builder
	for _, d := range e.b.Pending[before:] {
		out.WriteString(d.Text)
	}
	return out.String(), ms
}

func (e *w12Trial) mustSend(line string, at time.Time, want string) string {
	e.t.Helper()
	reply, _ := e.send(w12Step{Send: line}, at)
	if !strings.Contains(reply, want) {
		e.t.Fatalf("setup %s: got %q", line, reply)
	}
	return reply
}

func (e *w12Trial) writeIndex(at time.Time) {
	e.t.Helper()
	var raw strings.Builder
	enc := json.NewEncoder(&raw)
	for _, n := range e.notes {
		if err := enc.Encode(n); err != nil {
			e.t.Fatal(err)
		}
	}
	file := e.b.app.Index.File
	if err := os.WriteFile(file, []byte(raw.String()), 0600); err != nil {
		e.t.Fatal(err)
	}
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(raw.String())))
	watermark, err := json.Marshal(dataops.IndexWatermark{Refreshed: at, SHA256: sum})
	if err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(file+".watermark.json", watermark, 0600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *w12Trial) scope() learning.Scope {
	return learning.Scope{Owner: e.b.app.Session.ID, Project: "go"}
}

func (e *w12Trial) counts(at time.Time) w12Counts {
	e.t.Helper()
	s, err := e.db.LearningQuality(e.t.Context(), e.scope(), at)
	if err != nil {
		e.t.Fatal(err)
	}
	counts := w12Counts{Events: len(s.Events), Plans: len(e.b.Plans), Reminders: len(e.b.Tasks), Retests: len(e.b.Retests)}
	for _, p := range e.b.Plans {
		if p.Status == planner.Approved {
			counts.Approved++
		}
	}
	return counts
}

func (e *w12Trial) fault(kind string, at time.Time) string {
	e.t.Helper()
	switch kind {
	case "old-index":
		e.writeIndex(at.Add(-48 * time.Hour))
	case "index-mismatch":
		if err := os.WriteFile(e.b.app.Index.File, []byte("{}\n"), 0600); err != nil {
			e.t.Fatal(err)
		}
	case "refresh":
		e.b.LearningPollAt = at
		e.writeIndex(at)
	case "poll-stale":
		e.b.LearningPollAt = at.Add(-11 * time.Minute)
	case "event-gap":
		p := e.b.planByID(e.openID)
		p.Completed = map[int]time.Time{1: at}
	case "reload":
		if err := e.b.startLearning(e.t.Context(), e.db); err != nil {
			e.t.Fatal(err)
		}
	case "revoke-queued":
		if len(e.b.Pending) == 0 {
			e.t.Fatal("no queued reply to check")
		}
		for i := range e.notes {
			e.notes[i].Revoked = true
		}
		e.writeIndex(at)
		d := &e.b.Pending[len(e.b.Pending)-1]
		e.b.checkReview(d, at)
		return d.Text
	default:
		e.t.Fatal("unknown W12 fault", kind)
	}
	if err := e.b.save(); err != nil {
		e.t.Fatal(err)
	}
	return ""
}
