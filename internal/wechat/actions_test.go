package wechat

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"personal-agent/internal/planner"
	"personal-agent/internal/postgres"
	"personal-agent/internal/tools"
)

func sendAction(t *testing.T, b *bot, id int, line string, at time.Time) string {
	t.Helper()
	m := inbound(t)
	m.ID = json.RawMessage(fmt.Sprint(id))
	m.Items[0].Text.Text = line
	n := len(b.Pending)
	if err := b.acceptAt(t.Context(), m, at); err != nil {
		t.Fatal(err)
	}
	if n == len(b.Pending) {
		return ""
	}
	return b.Pending[len(b.Pending)-1].Text
}

func TestToolApprovalAndRestart(t *testing.T) {
	b := fixture(t)
	now := time.Date(2030, 1, 1, 9, 0, 0, 123, china)
	b.Project = "work"
	send := func(id int, line string) string {
		t.Helper()
		reply := sendAction(t, b, id, line, now)
		b = restart(t, b)
		return reply
	}
	if got := send(1, "/tools"); !strings.Contains(got, moveReminder) {
		t.Fatal(got)
	}
	line := `/tool reminder.create {"after":"10m","text":"private-content"}`
	if got := send(2, line); !strings.Contains(got, "09:10:00") || len(b.Tasks) != 0 || len(b.Actions.Pending) != 1 {
		t.Fatal(got)
	}
	id := b.Actions.Pending[0].ID
	if got := send(2, line); got != "" || len(b.Actions.Pending) != 1 {
		t.Fatal("duplicate proposal")
	}
	if got := send(3, "/tools pending"); !strings.Contains(got, id) {
		t.Fatal(got)
	}
	if got := send(4, "/tool info "+id); !strings.Contains(got, "private-content") {
		t.Fatal(got)
	}
	approve := "/tool approve " + id
	m := inbound(t)
	m.From = "other"
	m.Items[0].Text.Text = approve
	if err := b.acceptAt(t.Context(), m, now); err != nil || len(b.Tasks) != 0 {
		t.Fatal("wrong owner")
	}
	send(5, "/project other")
	if got := send(6, approve); len(b.Tasks) != 0 || len(b.Actions.Pending) != 1 || strings.Contains(got, "private-content") {
		t.Fatal(got)
	}
	send(7, "/project work")
	send(8, approve+" extra")
	if len(b.Tasks) != 0 {
		t.Fatal("accepted edited approval")
	}
	now = now.Add(time.Minute)
	if got := send(9, approve); !strings.Contains(got, "已设置") || len(b.Tasks) != 1 || !b.Tasks[0].At.Equal(now.Add(9*time.Minute)) {
		t.Fatal(got, b.Tasks)
	}
	send(9, approve)
	send(10, approve)
	if len(b.Tasks) != 1 || b.Serial != 1 || len(b.Actions.Pending) > 0 {
		t.Fatal("repeat execution")
	}
	if got := send(11, "/tools audit"); !strings.Contains(got, "approved") || strings.Contains(got, "private-content") {
		t.Fatal(got)
	}
	if got := send(12, "/agent 把提醒 #1 改到明天 09:00"); !strings.Contains(got, "2030-01-02 09:00") || b.Tasks[0].At.Day() != 1 {
		t.Fatal(got)
	}
	move := b.Actions.Pending[0].ID
	send(13, `/tool reminder.cancel {"id":"1"}`)
	cancel := b.Actions.Pending[1].ID
	send(14, "/tool approve "+move)
	if got := send(15, "/tool approve "+cancel); !strings.Contains(got, "变化") || len(b.Tasks) != 1 || b.Tasks[0].At.In(china).Day() != 2 {
		t.Fatal(got)
	}
}

func TestToolPermissionsAndRollback(t *testing.T) {
	b := fixture(t)
	at := time.Date(2030, 1, 1, 9, 0, 0, 0, china)
	i := 0
	send := func(line string) string { i++; return sendAction(t, b, i, line, at) }
	send("/tools ask reminder.create")
	send("/agent 十分钟后提醒我休息")
	if len(b.Tasks) > 0 || len(b.Actions.Pending) != 1 {
		t.Fatal("bypassed ask")
	}
	id := b.Actions.Pending[0].ID
	send("/tools off reminder.create")
	for _, line := range []string{"/daily 10:00 hello", "/remind 1h hello", "明天上午九点提醒我准备面试", `/tool reminder.create {"after":"10m","text":"secret"}`} {
		if got := send(line); !strings.Contains(got, "停用") {
			t.Fatal(got)
		}
	}
	r := studyPlan("", at, 1)
	r.Reminder = at.Add(time.Hour)
	b.Plans = []planner.Run{r}
	send("/approve " + r.ID + " both")
	if b.Plans[0].Status != planner.Draft || b.Plans[0].Archive != "" {
		t.Fatal("partial plan write")
	}
	send("/tools on reminder.create")
	send("/tool approve " + id)
	if len(b.Actions.Pending) != 0 || len(b.Tasks) != 0 {
		t.Fatal("revived revoked action")
	}
	send("/tools ask digest.set")
	send("/digest on 08:30 21:00")
	if b.Digest.Morning != "" || len(b.Actions.Pending) != 1 {
		t.Fatal("digest bypass")
	}
	send("/tool approve " + b.Actions.Pending[0].ID)
	if b.Digest.Morning != "08:30" {
		t.Fatal("digest not applied")
	}
	send("/tools off digest.set")
	send("/digest off")
	if b.Digest.Morning != "" {
		t.Fatal("must always be able to unsubscribe")
	}
	send(`/tool reminder.create {"after":"1m","text":"private"}`)
	id = b.Actions.Pending[0].ID
	at = at.Add(time.Minute)
	send("/tool approve " + id)
	if len(b.Tasks) != 0 || len(b.Actions.Pending) != 0 {
		t.Fatal("executed late action")
	}
	send(`/tool reminder.create {"after":"10m","text":"private"}`)
	id = b.Actions.Pending[0].ID
	b.file = filepath.Join(t.TempDir(), "missing", "state.json")
	m := inbound(t)
	m.Items[0].Text.Text = "/tool approve " + id
	if err := b.acceptAt(t.Context(), m, at); err == nil || len(b.Tasks) != 0 || len(b.Actions.Pending) != 1 {
		t.Fatal("uncommitted state escaped")
	}
}

// Exercise two independent consumers against the same durable snapshot.
func TestToolsPostgres(t *testing.T) {
	ctx := t.Context()
	db, err := postgres.Open(ctx, learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	open := func() *bot {
		b := fixture(t)
		b.app.Session.ID = "approval-integration"
		if err := b.startLearning(ctx, db); err != nil {
			t.Fatal(err)
		}
		return b
	}
	b := open()
	at := time.Now()
	line := `/tool reminder.create {"after":"10m","text":"private-text"}`
	sendAction(t, b, 1, line, at)
	if len(b.Actions.Pending) != 1 {
		t.Fatal("missing approval")
	}
	id := b.Actions.Pending[0].ID
	b.Seen = nil
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	b = open()
	sendAction(t, b, 1, line, at)
	if len(b.Actions.Pending) != 1 || len(b.Pending) != 1 {
		t.Fatal("duplicate proposal")
	}
	var wg sync.WaitGroup
	for i := 2; i <= 3; i++ {
		worker := open()
		m := inbound(t)
		m.ID = json.RawMessage(fmt.Sprint(i))
		m.Items[0].Text.Text = "/tool approve " + id
		wg.Go(func() {
			if err := worker.acceptAt(ctx, m, at.Add(time.Second)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	b = open()
	if len(b.Tasks) != 1 || b.Serial != 1 || len(b.Actions.Pending) != 0 || len(b.Pending) != 3 {
		t.Fatal("non-atomic approval")
	}
	approved := 0
	for _, e := range b.Actions.Audit {
		if e.Status == "approved" {
			approved++
		}
	}
	if approved != 1 || b.Actions.Mode(createReminder) != tools.Default {
		t.Fatal("unexpected audit")
	}
}

func TestToolOutboxRevalidation(t *testing.T) {
	b := fixture(t)
	at := time.Date(2030, 1, 1, 9, 0, 0, 0, china)
	sendAction(t, b, 1, `/tool reminder.create {"after":"5m","text":"private-draft"}`, at)
	b = restart(t, b)
	b.checkReview(&b.Pending[0], at.Add(time.Second))
	if !strings.Contains(b.Pending[0].Text, "private-draft") || len(b.Tasks) != 0 {
		t.Fatal("preview was lost or applied")
	}
	sendAction(t, b, 2, "/tool reject "+b.Actions.Pending[0].ID, at)
	b.checkReview(&b.Pending[0], at.Add(time.Second))
	if strings.Contains(b.Pending[0].Text, "private-draft") || len(b.Tasks) != 0 {
		t.Fatal("sent stale preview")
	}
	sendAction(t, b, 3, "/remind 1h private-list", at)
	sendAction(t, b, 4, "/reminders", at)
	if !strings.Contains(b.Pending[3].Text, "private-list") {
		t.Fatal("missing read")
	}
	sendAction(t, b, 5, "/tools off reminder.list", at)
	sendAction(t, b, 6, "/tools on reminder.list", at)
	if strings.Contains(b.Pending[3].Text, "private-list") {
		t.Fatal("resurrected revoked read")
	}
	sendAction(t, b, 7, `/tool digest.set {"morning":"08:30","evening":"21:00"}`, at)
	sendAction(t, b, 8, "/digest off", at)
	if len(b.Actions.Pending) != 0 {
		t.Fatal("pending opt-in survived unsubscribe")
	}
}
