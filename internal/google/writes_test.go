package google

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	cal "google.golang.org/api/calendar/v3"
	gmail "google.golang.org/api/gmail/v1"

	"personal-agent/internal/observe"
	"personal-agent/internal/policy"
)

func TestReadOnlyReconciliationAfterLostSend(t *testing.T) {
	s, db := setup(t)
	bind(t, s)
	var id string
	sends, queries := 0, 0
	to := "wrong@example.org"
	s.client.Transport = round(func(q *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(q.URL.Path, "/messages/abcd"):
			return respond(200, fakeMail())
		case strings.HasSuffix(q.URL.Path, "/messages/send"):
			sends++
			return nil, io.ErrUnexpectedEOF
		case strings.HasSuffix(q.URL.Path, "/messages"):
			if q.Method != "GET" || q.URL.Query().Get("q") != "in:sent rfc822msgid:"+id+"@personal-agent.invalid" {
				t.Fatal("incorrect verification search")
			}
			queries++
			return respond(200, gmail.ListMessagesResponse{Messages: []*gmail.Message{{Id: "fe"}}})
		case strings.HasSuffix(q.URL.Path, "/messages/fe"):
			if q.Method != "GET" {
				t.Fatal("reconciliation mutated provider state")
			}
			return respond(200, gmail.Message{Id: "fe", LabelIds: []string{"SENT"}, Payload: &gmail.MessagePart{Headers: []*gmail.MessagePartHeader{
				{Name: "To", Value: to}, {Name: "Message-ID", Value: "<" + id + "@personal-agent.invalid>"},
			}}})
		}
		t.Fatalf("unexpected call %s", q.URL.Path)
		return nil, nil
	})
	id = ticketID(t, execute(t, s, "/gmail reply abcd private-body"))
	lost := s.Execute(t.Context(), "p", "/google send "+id, nil)
	if !lost.Failed || !strings.Contains(lost.Text, "/google info "+id) {
		t.Fatal("lost response must provide recovery instructions")
	}
	// Another process sees only the encrypted reservation.
	restarted, err := newService(s.config, s.owner, db, nil)
	if err != nil {
		t.Fatal(err)
	}
	restarted.client.Transport = s.client.Transport
	if !restarted.Execute(t.Context(), "other", "/google info "+id, nil).Failed || queries != 0 {
		t.Fatal("project boundary bypassed")
	}
	if !restarted.Execute(t.Context(), "p", "/google info "+id, nil).Failed {
		t.Fatal("recipient mismatch was accepted")
	}
	to = "hr@example.org"
	ctx := observe.New(t.Context(), "google", "", time.Now())
	v := restarted.Execute(ctx, "p", "/google info "+id, nil)
	if v.Failed || !strings.Contains(v.Text, "已发送中核验") {
		t.Fatal(v)
	}
	if execute(t, restarted, "/google send "+id) != v.Text || sends != 1 || queries != 2 {
		t.Fatal("replayed provider write")
	}
	trace, _ := json.Marshal(observe.Snapshot(ctx, 200))
	if !strings.Contains(string(trace), "google.reconcile") || strings.Contains(string(trace), id) || strings.Contains(string(trace), to) {
		t.Fatal("invalid sanitized reconciliation trace")
	}
}

func TestConditionalCalendarCompensation(t *testing.T) {
	for _, tc := range []string{"create", "move", "edited", "lost", "failed-inverse"} {
		t.Run(tc, func(t *testing.T) {
			s, db := setup(t)
			bind(t, s)
			const oldStart = "2027-04-07T11:30:00+08:00"
			const oldEnd = "2027-04-07T12:00:00+08:00"
			ev := &cal.Event{Id: newEventID(), Summary: "private-calendar-title", Etag: "before",
				Start: &cal.EventDateTime{DateTime: oldStart}, End: &cal.EventDateTime{DateTime: oldEnd},
				ExtendedProperties: &cal.EventExtendedProperties{Private: map[string]string{"origin": "personal-agent"}}}
			writes := 0
			s.client.Transport = round(func(q *http.Request) (*http.Response, error) {
				switch {
				case strings.HasSuffix(q.URL.Path, "/freeBusy"):
					return respond(200, map[string]any{"calendars": map[string]any{"primary": map[string]any{}}})
				case strings.HasSuffix(q.URL.Path, "/testcal/events"):
					if q.Method == "GET" {
						return respond(200, map[string]any{})
					}
					if q.Method != "POST" {
						t.Fatal(q.Method)
					}
					writes++
					if e := json.NewDecoder(q.Body).Decode(&ev); e != nil {
						t.Fatal(e)
					}
					ev.Etag = "written"
					if tc == "lost" {
						return nil, io.ErrUnexpectedEOF
					}
					ev.Summary = "different"
					return respond(200, ev)
				case strings.Contains(q.URL.Path, "/testcal/events/"):
					switch q.Method {
					case "GET":
						if ev == nil {
							return respond(410, map[string]any{})
						}
						if tc == "edited" {
							ev.Etag = "another-editor"
						}
						return respond(200, ev)
					case "DELETE":
						writes++
						if q.Header.Get("If-Match") != "written" {
							t.Fatal("rollback lacks ETag")
						}
						if tc == "failed-inverse" {
							return respond(412, map[string]any{})
						}
						ev = nil
						return respond(204, nil)
					case "PATCH":
						writes++
						if q.Header.Get("If-Match") != ev.Etag {
							t.Fatal("wrong conditional update")
						}
						var patch cal.Event
						if e := json.NewDecoder(q.Body).Decode(&patch); e != nil {
							t.Fatal(e)
						}
						ev.Start, ev.End = patch.Start, patch.End
						ev.Etag = "restored"
						if writes == 1 {
							ev.Start.DateTime = "2027-05-07T12:30:00+08:00"
							ev.Etag = "written"
						}
						return respond(200, ev)
					}
				}
				t.Fatalf("unexpected %s %s", q.Method, q.URL.Path)
				return nil, nil
			})
			cmd := "/calendar create 明天 12:00 45 private-calendar-title"
			if tc == "move" {
				cmd = "/calendar move " + ev.Id + " 明天 13:00 45"
			}
			preview := execute(t, s, cmd)
			if !strings.Contains(preview, "撤销") {
				t.Fatal("rollback missing from approval")
			}
			id := ticketID(t, preview)
			ctx := observe.New(t.Context(), "google", "", time.Now())
			v := s.Execute(ctx, "p", "/google approve "+id, nil)
			if !v.Failed {
				t.Fatal("inconsistent response marked successful")
			}
			replay := s.Execute(t.Context(), "p", "/google approve "+id, nil)
			if !replay.Failed || replay.Text != v.Text {
				t.Fatal("replay lost original outcome")
			}
			switch tc {
			case "edited", "lost":
				if writes != 1 || ev == nil {
					t.Fatal("rolled back another version or an uncertain write")
				}
				if tc == "lost" && (!strings.Contains(execute(t, s, "/google info "+id), "回读核验") || writes != 1) {
					t.Fatal("could not reconcile original create")
				}
				return
			case "failed-inverse":
				if writes != 2 || ev == nil || !strings.Contains(v.Text, "待核实") {
					t.Fatal("unverified rollback reported success")
				}
				return
			}
			if writes != 2 || !strings.Contains(v.Text, "已撤销") {
				t.Fatal("missing verified compensation", v, writes)
			}
			if tc == "create" && ev != nil {
				t.Fatal("create not rolled back")
			}
			if tc == "move" && (ev.Start.DateTime != oldStart || ev.End.DateTime != oldEnd) {
				t.Fatal("original slot not restored")
			}
			trace := observe.Snapshot(ctx, 500)
			var verifyFailed, compensated, approved bool
			for _, span := range trace.Spans {
				verifyFailed = verifyFailed || span.Stage == "google.verify" && !span.OK
				compensated = compensated || span.Stage == "google.compensate" && span.OK
			}
			for _, d := range trace.Decisions {
				approved = approved || d.Effect == policy.Allow && d.Reason == "approved" && strings.HasPrefix(d.Tool, "google.calendar.")
			}
			raw, _ := json.Marshal(trace)
			if !approved || !verifyFailed || !compensated || strings.Contains(string(raw)+strings.Join(db.log, " "), "private-calendar-title") {
				t.Fatal("trace missing facts or leaking content")
			}
		})
	}
}

func TestCalendarInitRequiresReadback(t *testing.T) {
	s, _ := setup(t)
	bind(t, s)
	r, _ := s.load(t.Context(), "p")
	r.Calendar = ""
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	writes := 0
	verified := false
	s.client.Transport = round(func(q *http.Request) (*http.Response, error) {
		if q.Method == "POST" {
			writes++
			return respond(200, cal.Calendar{Id: "generated"})
		}
		if q.Method != "GET" || !strings.HasSuffix(q.URL.Path, "/calendars/generated") {
			t.Fatal("unexpected verification")
		}
		if !verified {
			return nil, io.ErrUnexpectedEOF
		}
		return respond(200, cal.Calendar{Id: "generated", Summary: "Personal Agent", TimeZone: "Asia/Shanghai"})
	})
	id := ticketID(t, execute(t, s, "/calendar init"))
	if !s.Execute(t.Context(), "p", "/google approve "+id, nil).Failed {
		t.Fatal("unverified calendar accepted")
	}
	r, _ = s.load(t.Context(), "p")
	if r.Calendar != "" || !s.Execute(t.Context(), "p", "/calendar init", nil).Failed {
		t.Fatal("could create duplicate calendar")
	}
	verified = true
	execute(t, s, "/google info "+id)
	r, _ = s.load(t.Context(), "p")
	if writes != 1 || r.Calendar != "generated" {
		t.Fatal("did not recover calendar binding")
	}
}

func TestCalendarInitResumesLegacyReceipt(t *testing.T) {
	s, db := setup(t)
	bind(t, s)
	r, err := s.load(t.Context(), "p")
	if err != nil {
		t.Fatal(err)
	}
	const id = "legacy1234567890"
	r.Calendar = ""
	legacy, err := json.Marshal(struct {
		*state
		Results map[string]any
	}{r.state, map[string]any{
		id: map[string]any{
			"Project": "p", "At": time.Now().Add(-2 * commandTimeout), "Text": "pending readback",
			"Verify": map[string]string{"Kind": "init", "Calendar": "generated"},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.GoogleSave(t.Context(), s.owner, r.revision, s.Seal("state", legacy)); err != nil {
		t.Fatal(err)
	}
	reads := 0
	s.client.Transport = round(func(q *http.Request) (*http.Response, error) {
		if q.Method != "GET" || !strings.HasSuffix(q.URL.Path, "/calendars/generated") {
			t.Fatalf("unexpected %s %s", q.Method, q.URL.Path)
		}
		reads++
		return respond(200, cal.Calendar{Id: "generated", Summary: "Personal Agent", TimeZone: "Asia/Shanghai"})
	})
	execute(t, s, "/google info "+id)
	execute(t, s, "/google approve "+id)
	r, err = s.load(t.Context(), "p")
	if err != nil || r.Calendar != "generated" || reads != 1 || r.Results[id].Phase != completed {
		t.Fatal("legacy receipt did not complete exactly once", reads, err)
	}
}
