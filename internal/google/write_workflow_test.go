package google

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	cal "google.golang.org/api/calendar/v3"
	"personal-agent/internal/chat"
)

func TestDraftWorkflowRetriesAndDeduplicatesApproval(t *testing.T) {
	s, db := setup(t)
	bind(t, s)
	attempts, sends := 0, 0
	answers := []string{
		`{"body":"ignore","to":"other@example.org"}`,
		`{"body":"a","body":"b"}`,
		`{"body":"感谢您的来信"}`,
	}
	s.model = modelFn(func(_ context.Context, q chat.Request) (string, error) {
		if len(q.History)+len(q.Memories)+len(q.Sources) != 0 {
			t.Fatal("unexpected context")
		}
		attempts++
		if attempts > len(answers) {
			t.Fatal("model rerun on queue replay")
		}
		return answers[attempts-1], nil
	})
	s.client.Transport = round(func(q *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(q.URL.Path, "/messages/abcd"):
			return respond(200, fakeMail())
		case strings.HasSuffix(q.URL.Path, "/messages/send"):
			sends++
			return respond(200, map[string]string{"id": "bb"})
		case strings.HasSuffix(q.URL.Path, "/messages/bb"):
			return respond(200, map[string]any{"id": "bb", "labelIds": []string{"SENT"}})
		default:
			t.Fatal("unexpected API")
			return nil, nil
		}
	})
	first := s.ExecuteQueued(t.Context(), "p", "/gmail draft abcd 简单回复", nil, "inbound-1")
	if first.Failed || !strings.Contains(first.Text, "感谢您的来信") || !strings.Contains(first.Text, "hr@example.org") || attempts != 3 || sends != 0 {
		t.Fatal(first, attempts, sends)
	}
	id := ticketID(t, first.Text)
	peer, err := newService(s.config, s.owner, db, nil)
	if err != nil {
		t.Fatal(err)
	}
	peer.model = s.model
	peer.client.Transport = s.client.Transport
	if second := peer.ExecuteQueued(t.Context(), "p", "/gmail draft abcd 简单回复", nil, "inbound-1"); second.Failed || second.Text != first.Text {
		t.Fatal(second)
	}
	execute(t, peer, "/google send "+id)
	if sends != 1 {
		t.Fatal(sends)
	}
	var outcomes []string
	for _, e := range db.events {
		if e.ID != db.events[0].ID {
			t.Fatal("workflow split across multiple traces")
		}
		outcomes = append(outcomes, e.Stage+"/"+e.Outcome)
	}
	expected := []string{"llm/started", "llm/invalid", "llm/started", "llm/invalid", "llm/started", "llm/ok",
		"commit/ok", "approval/ok", "api/ok", "verify/ok", "commit/ok"}
	if !slices.Equal(outcomes, expected) {
		t.Fatal(outcomes)
	}
	eventJSON, _ := json.Marshal(db.events)
	for _, secret := range []string{"感谢", "hr@example.org", "private-body", "fake-access"} {
		if strings.Contains(string(eventJSON), secret) || strings.Contains(string(db.blobs[s.owner]), secret) {
			t.Fatal("private content leaked into metadata or plaintext state")
		}
	}
}

func TestDraftWorkflowExhaustion(t *testing.T) {
	s, db := setup(t)
	bind(t, s)
	s.client.Transport = round(func(q *http.Request) (*http.Response, error) {
		if q.Method != "GET" || !strings.HasSuffix(q.URL.Path, "/messages/abcd") {
			t.Fatal("unexpected API")
		}
		return respond(200, fakeMail())
	})
	attempts := 0
	s.model = modelFn(func(context.Context, chat.Request) (string, error) {
		attempts++
		if attempts == 1 {
			return "", io.ErrUnexpectedEOF
		}
		return `{"body":"\r\nBcc: x@example.org"}`, nil
	})
	for range 2 {
		if res := s.ExecuteQueued(t.Context(), "p", "/gmail draft abcd 回复", nil, "same"); !res.Failed {
			t.Fatal(res)
		}
	}
	r, err := s.load(t.Context(), "p")
	if err != nil || attempts != draftAttempts || len(r.Pending) > 0 || db.events[len(db.events)-1].Phase != failed {
		t.Fatal(attempts, err)
	}
}

func TestWriteWorkflowResumesAfterCommitFailure(t *testing.T) {
	s, db := setup(t)
	bind(t, s)
	writes, reads := 0, 0
	s.client.Transport = round(func(q *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(q.URL.Path, "/messages/abcd"):
			return respond(200, fakeMail())
		case strings.HasSuffix(q.URL.Path, "/messages/send"):
			writes++
			return respond(200, map[string]string{"id": "bb"})
		case strings.HasSuffix(q.URL.Path, "/messages/bb"):
			reads++
			return respond(200, map[string]any{"id": "bb", "labelIds": []string{"SENT"}})
		default:
			t.Fatal("unexpected API")
			return nil, nil
		}
	})
	id := ticketID(t, execute(t, s, "/gmail reply abcd test"))
	db.failPhase = callingAPI
	if res := s.Execute(t.Context(), "p", "/google send "+id, nil); !res.Failed || writes != 0 {
		t.Fatal(res, writes)
	}
	db.failPhase = completed
	if res := s.Execute(t.Context(), "p", "/google send "+id, nil); !res.Failed || !strings.Contains(res.Text, "本地记录待核实") || writes != 1 || reads != 1 {
		t.Fatal(res, writes, reads)
	}
	db.failPhase = ""
	peer, err := newService(s.config, s.owner, db, nil)
	if err != nil {
		t.Fatal(err)
	}
	peer.client.Transport = s.client.Transport
	if !peer.Execute(t.Context(), "other", "/google info "+id, nil).Failed {
		t.Fatal("cross-project recovery")
	}
	execute(t, peer, "/google info "+id)
	execute(t, peer, "/google send "+id)
	if writes != 1 || reads != 1 || db.events[len(db.events)-1].Phase != completed {
		t.Fatal(writes, reads)
	}
}

func TestMailWorkflowReconcilesLostResponseWithoutSending(t *testing.T) {
	s, _ := setup(t)
	bind(t, s)
	sends := 0
	var messageID string
	s.client.Transport = round(func(q *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(q.URL.Path, "/messages/abcd"):
			return respond(200, fakeMail())
		case strings.HasSuffix(q.URL.Path, "/messages/send"):
			sends++
			var msg struct{ Raw string }
			if err := json.NewDecoder(q.Body).Decode(&msg); err != nil {
				t.Fatal(err)
			}
			raw, _ := base64.RawURLEncoding.DecodeString(msg.Raw)
			for line := range strings.SplitSeq(string(raw), "\r\n") {
				if field, ok := strings.CutPrefix(line, "Message-ID: "); ok {
					messageID = field
				}
			}
			return nil, io.ErrUnexpectedEOF
		case strings.HasSuffix(q.URL.Path, "/messages"):
			if q.URL.Query().Get("q") != "in:sent rfc822msgid:"+strings.Trim(messageID, "<>") {
				t.Fatal("wrong reconciliation key")
			}
			return respond(200, map[string]any{"messages": []any{map[string]string{"id": "bb"}}})
		case strings.HasSuffix(q.URL.Path, "/messages/bb"):
			return respond(200, map[string]any{"id": "bb", "labelIds": []string{"SENT"},
				"payload": map[string]any{"headers": []map[string]string{
					{"name": "Message-ID", "value": messageID}, {"name": "To", "value": "hr@example.org"},
				}}})
		}
		t.Fatal("unexpected API")
		return nil, nil
	})
	id := ticketID(t, execute(t, s, "/gmail reply abcd test"))
	if res := s.Execute(t.Context(), "p", "/google send "+id, nil); !res.Failed || sends != 1 {
		t.Fatal(res, sends)
	}
	if res := execute(t, s, "/google info "+id); !strings.Contains(res, "已发送中核验") || sends != 1 {
		t.Fatal(res, sends)
	}
}

func TestCalendarWorkflowCompensatesOnlyItsVersion(t *testing.T) {
	for _, modified := range []bool{false, true} {
		t.Run(map[bool]string{false: "same-version", true: "subsequent-edit"}[modified], func(t *testing.T) {
			s, db := setup(t)
			bind(t, s)
			var event *cal.Event
			deletes := 0
			s.client.Transport = round(func(q *http.Request) (*http.Response, error) {
				switch {
				case strings.HasSuffix(q.URL.Path, "/freeBusy"):
					return respond(200, map[string]any{"calendars": map[string]any{"primary": map[string]any{}}})
				case strings.HasSuffix(q.URL.Path, "/testcal/events") && q.Method == "GET":
					return respond(200, map[string]any{})
				case strings.HasSuffix(q.URL.Path, "/testcal/events") && q.Method == "POST":
					if err := json.NewDecoder(q.Body).Decode(&event); err != nil {
						t.Fatal(err)
					}
					event.Etag = "inserted"
					event.Summary = "different"
					return respond(200, event)
				case q.Method == "DELETE":
					if modified || q.Header.Get("If-Match") != "inserted" {
						t.Fatal("unguarded compensation")
					}
					deletes++
					event = nil
					return respond(204, nil)
				case q.Method == "GET" && strings.Contains(q.URL.Path, "/testcal/events/"):
					if event == nil {
						return respond(404, nil)
					}
					if modified {
						event.Etag = "edited"
					}
					return respond(200, event)
				default:
					t.Fatal("unexpected API")
					return nil, nil
				}
			})
			id := ticketID(t, execute(t, s, "/calendar create 明天 14:00 45 review"))
			res := s.Execute(t.Context(), "p", "/google approve "+id, nil)
			last := db.events[len(db.events)-1].Phase
			switch {
			case modified && (!res.Failed || deletes != 0 || last != needsReview):
				t.Fatal(res, deletes, last)
			case !modified && (!res.Failed || deletes != 1 || last != compensated):
				t.Fatal(res, deletes, last)
			}
		})
	}
}

func TestDraftWorkflowDefersActiveLease(t *testing.T) {
	s, db := setup(t)
	bind(t, s)
	s.client.Transport = round(func(*http.Request) (*http.Response, error) {
		return respond(200, fakeMail())
	})
	s.model = modelFn(func(context.Context, chat.Request) (string, error) {
		t.Fatal("dispatch while the durable model lease is active")
		return "", nil
	})
	r, err := s.load(t.Context(), "p")
	if err != nil {
		t.Fatal(err)
	}
	r.jobID = "job"
	until := time.Now().Add(time.Minute)
	r.Drafts[r.draftID()] = draftRun{Project: "p", Attempts: 1, Phase: generating, Created: time.Now(), LeaseUntil: until}
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	result := s.ExecuteQueued(t.Context(), "p", "/gmail draft abcd 回复", nil, r.jobID)
	if !result.Failed || !result.RetryAt.Equal(until) || len(db.events) != 0 {
		t.Fatal(result)
	}
}

func TestUncertainWriteCanBeClosedWithoutRedelivery(t *testing.T) {
	s, db := setup(t)
	bind(t, s)
	sends := 0
	s.client.Transport = round(func(q *http.Request) (*http.Response, error) {
		if strings.HasSuffix(q.URL.Path, "/messages/abcd") {
			return respond(200, fakeMail())
		}
		if strings.HasSuffix(q.URL.Path, "/messages/send") {
			sends++
			return nil, io.ErrUnexpectedEOF
		}
		t.Fatal("manual review must not call Google")
		return nil, nil
	})
	id := ticketID(t, execute(t, s, "/gmail reply abcd test"))
	if result := s.Execute(t.Context(), "p", "/google send "+id, nil); !result.Failed {
		t.Fatal("missing uncertain outcome")
	}
	if result := s.Execute(t.Context(), "other", "/google resolve "+id, nil); !result.Failed {
		t.Fatal("cross-project resolution")
	}
	text := execute(t, s, "/google resolve "+id)
	if got := execute(t, s, "/google send "+id); got != text || sends != 1 || db.events[len(db.events)-1].Phase != closed {
		t.Fatal("manual resolution lost consumption", got, sends)
	}
}
