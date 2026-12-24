package wechat

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"personal-agent/internal/planner"
	"personal-agent/internal/postgres"
)

func TestCoachPostgres(t *testing.T) {
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	b := fixture(t)
	b.app.Session.ID, b.Project = "w8-coach", "go"
	b.app.Index.File = reviewIndexFile(t)
	monday := analyticsDay(15, 9)
	plan := studyPlan("go", monday, 1)
	b.Plans = []planner.Run{plan}
	if err := b.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	serial := int64(200)
	send := func(line string, now time.Time) string {
		t.Helper()
		serial++
		m := inbound(t)
		m.ID = json.RawMessage(fmt.Sprint(serial))
		m.Items[0].Text.Text = line
		start := len(b.Pending)
		if err := b.acceptAt(t.Context(), m, now); err != nil {
			t.Fatal(err)
		}
		var reply strings.Builder
		for _, d := range b.Pending[start:] {
			reply.WriteString(d.Text)
		}
		return reply.String()
	}
	if got := send("/approve "+plan.ID+" track", monday); !strings.Contains(got, "已确认") {
		t.Fatal(got)
	}
	got := ticketID.FindStringSubmatch(send("/quiz go", monday))
	if len(got) != 2 {
		t.Fatal("no question")
	}
	if reply := send("/answer "+got[1]+" A", monday); !strings.Contains(reply, "未通过") {
		t.Fatal(reply)
	}
	wed := analyticsDay(17, 12)
	for _, mode := range []string{"fixed", "single", "multi"} {
		reply := send("/coach 45 "+mode, wed)
		for _, want := range []string{"本周到期 1 项", "未通过", "[cancel-rule]", "[cancel-example]", "建议安排"} {
			if !strings.Contains(reply, want) {
				t.Fatalf("%s missing %s in %q", mode, want, reply)
			}
		}
		if mode != "fixed" && !strings.Contains(reply, "已用固定流程") {
			t.Fatal("expected local model fallback", reply)
		}
		if d := b.Pending[len(b.Pending)-1]; d.Review == nil || d.Review.Project != "go" {
			t.Fatal("missing coach guard")
		}
	}

	// Run the job through the worker, then switch projects before committing its reply.
	b.cloud = &cloud{db: db, done: make(chan response, 1)}
	b.Jobs = []job{{ID: "coach-job", Line: "/coach 45 multi", Project: "go", Token: "ctx"}}
	ack := &reviewAck{}
	if err := b.dispatch(t.Context(), amqp.Delivery{Acknowledger: ack, Body: []byte("coach-job")}); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-b.cloud.done:
		if r.review == nil {
			t.Fatal("missing project guard")
		}
		b.setProject("other")
		if err := b.finish(r); err != nil {
			t.Fatal(err)
		}
		if !ack.acked || len(b.Jobs) != 0 || b.Pending[len(b.Pending)-1].Text != staleReview {
			t.Fatal("coach result reached another project")
		}
	case <-time.After(25 * time.Second):
		t.Fatal("coach worker stuck")
	}
}
