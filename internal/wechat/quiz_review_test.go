package wechat

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"personal-agent/internal/knowledge"
	"personal-agent/internal/postgres"
)

func reviewIndexFile(t *testing.T) string {
	t.Helper()
	if path := os.Getenv("PA_W7_INDEX"); path != "" {
		return path
	}
	return "../../testdata/w7-review.ndjson"
}

type reviewAck struct{ acked bool }

func (a *reviewAck) Ack(_ uint64, _ bool) error     { a.acked = true; return nil }
func (a *reviewAck) Nack(_ uint64, _, _ bool) error { return fmt.Errorf("unexpected nack") }
func (a *reviewAck) Reject(_ uint64, _ bool) error  { return fmt.Errorf("unexpected reject") }

func TestQuizReviewPostgres(t *testing.T) {
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	b := fixture(t)
	b.app.Session.ID, b.Project = "quiz-rag", "go"
	b.app.Index.File = reviewIndexFile(t)
	if err := b.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2030, 4, 17, 10, 0, 0, 0, china)
	serial := 30
	send := func(line string) string {
		t.Helper()
		serial++
		m := inbound(t)
		m.ID = json.RawMessage(fmt.Sprint(serial))
		m.Items[0].Text.Text = line
		start := len(b.Pending)
		if err := b.acceptAt(t.Context(), m, now); err != nil {
			t.Fatal(err)
		}
		var output strings.Builder
		for _, d := range b.Pending[start:] {
			output.WriteString(d.Text)
		}
		return output.String()
	}
	issued := ticketID.FindStringSubmatch(send("/quiz go"))
	if len(issued) != 2 {
		t.Fatal("no quiz issued")
	}
	command := "/quiz explain " + issued[1]
	if reply := send(command); !strings.Contains(reply, "请先作答") {
		t.Fatal(reply)
	}
	send("/answer " + issued[1] + " A")
	reply := send(command)
	if !strings.Contains(reply, "[cancel-rule]") || !strings.Contains(reply, "[cancel-example]") ||
		strings.Contains(reply, "foreign-go") || !strings.Contains(reply, "补查一次") {
		t.Fatal(reply)
	}
	if d := b.Pending[len(b.Pending)-1]; d.Review == nil || d.Review.Project != "go" || len(d.Review.Sources) != 2 {
		t.Fatal(d)
	}
	send("/project other")
	if reply = send(command); !strings.Contains(reply, "找不到该题") {
		t.Fatal(reply)
	}
	send("/project go")

	// Exercise the same job worker and outbox used by the cloud service.
	b.cloud = &cloud{db: db, done: make(chan response, 1)}
	b.Jobs = []job{{ID: "review-job", Line: command, Project: "go", Token: "ctx"}}
	ack := &reviewAck{}
	d := amqp.Delivery{Acknowledger: ack, Body: []byte("review-job")}
	if err := b.dispatch(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-b.cloud.done:
		if result.review == nil || !strings.Contains(result.answer, "[cancel-example]") {
			t.Fatal(result.answer)
		}
		b.setProject("other") // Owner switches project while the worker is running.
		if err := b.finish(result); err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("worker did not finish")
	}
	if !ack.acked || len(b.Jobs) != 0 || b.Pending[len(b.Pending)-1].Text != staleReview {
		t.Fatal("worker sent evidence into the new project")
	}
	b.cloud = nil
	b.setProject("go")
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	send("/quiz correct " + issued[1] + " pass 本人确认已掌握")
	if got := send(command); !strings.Contains(got, "当前判定已通过") {
		t.Fatal(got)
	}
}

func TestRevocationBeforeSendSurvivesRestart(t *testing.T) {
	b := fixture(t)
	b.Project = "go"
	b.app.Index = knowledge.Index{File: filepath.Join(t.TempDir(), "index.ndjson")}
	n := knowledge.Note{ID: "cancel-rule", Project: "go", Path: "a.md", Title: "原笔记", Text: "仅旧证据", Version: "a"}
	write := func(n knowledge.Note) {
		t.Helper()
		raw, err := json.Marshal(n)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(b.app.Index.File, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now()
	write(n)
	snap, err := b.app.Index.ReviewSnapshot("go", at)
	if err != nil {
		t.Fatal(err)
	}
	rev, ok := snap.Revision(n.ID)
	if !ok {
		t.Fatal("missing revision")
	}
	b.queueReview("[cancel-rule] 仅旧证据", "ctx", &reviewCitationGuard{Project: "go", Sources: []knowledge.Revision{rev}}, at)
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	b = restart(t, b)

	n.Revoked = true
	write(n)
	received := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msg struct{ Msg message }
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil || len(msg.Msg.Items) != 1 {
			t.Error("missing reply")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		received <- msg.Msg.Items[0].Text.Text
		fmt.Fprint(w, `{"ret":0}`)
	}))
	defer server.Close()
	b.Account.Base = server.URL
	if err := b.flush(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	select {
	case sent := <-received:
		if sent != staleReview {
			t.Fatal("revoked evidence reached delivery", sent)
		}
	default:
		t.Fatal("no delivery")
	}
}
