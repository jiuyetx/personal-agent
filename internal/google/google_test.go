package google

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"
	cal "google.golang.org/api/calendar/v3"
	gmail "google.golang.org/api/gmail/v1"
	"personal-agent/internal/chat"
)

type memoryDB struct {
	mu        sync.Mutex
	blobs     map[string][]byte
	rev       map[string]int64
	log       []string
	events    []Event
	failPhase phase
	fail      bool
}

func (m *memoryDB) GoogleLoad(ctx context.Context, owner string) ([]byte, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.blobs[owner], m.rev[owner], nil
}
func (m *memoryDB) GoogleSave(ctx context.Context, owner string, rev int64, raw []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rev[owner] != rev {
		return changed
	}
	m.rev[owner]++
	m.blobs[owner] = raw
	return nil
}
func (m *memoryDB) GoogleTransition(ctx context.Context, owner string, rev int64, raw []byte, event Event) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rev[owner] != rev {
		return ErrStaleRevision
	}
	if m.failPhase != "" && m.failPhase == event.Phase {
		return changed
	}
	m.rev[owner]++
	m.blobs[owner] = raw
	m.events = append(m.events, event)
	return nil
}
func (m *memoryDB) GoogleAudit(ctx context.Context, owner, id, stage, outcome string, ms int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return unavailable
	}
	m.log = append(m.log, id+stage+outcome)
	return nil
}

type round func(*http.Request) (*http.Response, error)

func (fn round) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }
func respond(code int, body any) (*http.Response, error) {
	data, _ := json.Marshal(body)
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
}
func setup(t *testing.T) (*Service, *memoryDB) {
	t.Helper()
	db := &memoryDB{blobs: map[string][]byte{}, rev: map[string]int64{}}
	s, err := newService(config{ClientID: "unit", Secret: "fake", Callback: "https://example.org/integrations/google/callback", Listen: "127.0.0.1:41235", Email: "user@example.org", Key: base64.StdEncoding.EncodeToString(make([]byte, 32))}, "one", db, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.client.Transport = round(func(q *http.Request) (*http.Response, error) {
		t.Fatalf("unexpected API call %s", q.URL.Path)
		return nil, nil
	})
	return s, db
}
func bind(t *testing.T, s *Service) {
	t.Helper()
	r, e := s.load(t.Context(), "")
	if e != nil {
		t.Fatal(e)
	}
	r.Epoch = "epoch-1"
	r.Grant = &oauth2.Token{AccessToken: "fake-access", RefreshToken: "fake-refresh", Expiry: time.Now().Add(time.Hour)}
	r.Scopes = []string{gmail.GmailReadonlyScope, gmail.GmailSendScope, cal.CalendarAppCreatedScope}
	r.Calendar = "testcal"
	if e = r.save(); e != nil {
		t.Fatal(e)
	}
}
func execute(t *testing.T, s *Service, line string) string {
	t.Helper()
	r := s.Execute(t.Context(), "p", line, nil)
	if r.Failed {
		t.Fatalf("%s: %s", line, r.Text)
	}
	return r.Text
}
func ticketID(t *testing.T, text string) string {
	t.Helper()
	m := regexp.MustCompile(`/google reject (\S+)`).FindStringSubmatch(text)
	if len(m) != 2 {
		t.Fatal(text)
	}
	return m[1]
}
func TestConsentAndIsolation(t *testing.T) {
	s, db := setup(t)
	called := 0
	s.client.Transport = round(func(q *http.Request) (*http.Response, error) {
		called++
		switch q.URL.Path {
		case "/token":
			q.ParseForm()
			if len(q.Form.Get("code_verifier")) < 43 {
				t.Fatal("missing PKCE")
			}
			return respond(200, map[string]any{"access_token": "fake-access", "refresh_token": "fake-refresh", "token_type": "Bearer", "expires_in": 3600})
		case "/oauth2/v2/userinfo":
			return respond(200, map[string]any{"email": "user@example.org", "verified_email": true})
		case "/revoke":
			return respond(200, nil)
		}
		t.Fatal(q.URL.Path)
		return nil, nil
	})
	link := strings.Split(execute(t, s, "/google connect calendar"), "\n")[1]
	u, e := url.Parse(link)
	if e != nil {
		t.Fatal(e)
	}
	q := u.Query()
	if q.Get("access_type") != "offline" || q.Get("code_challenge_method") != "S256" || strings.Contains(q.Get("scope"), "gmail") {
		t.Fatal("incorrect grant")
	}
	callback := func(state string) int {
		w := httptest.NewRecorder()
		s.callback(w, httptest.NewRequest("GET", "/integrations/google/callback?code=fake&state="+state, nil))
		return w.Code
	}
	if callback("bad") != 400 || called != 0 || callback(q.Get("state")) != 200 || callback(q.Get("state")) != 400 || called != 2 {
		t.Fatalf("unexpected OAuth exchange count %d", called)
	}
	if strings.Contains(string(db.blobs["one"]), "fake-") {
		t.Fatal("unencrypted credential")
	}
	db.blobs["two"] = db.blobs["one"]
	db.rev["two"] = db.rev["one"]
	other, _ := newService(s.config, "two", db, nil)
	if _, e = other.load(t.Context(), ""); e == nil {
		t.Fatal("cross account read")
	}
	if !s.Execute(t.Context(), "p", "/gmail search test", nil).Failed {
		t.Fatal("scope bypass")
	}
	epoch, _ := s.CurrentEpoch(t.Context())
	execute(t, s, "/google disconnect")
	if !s.Execute(t.Context(), "p", "/calendar list", &epoch).Failed || called != 3 {
		t.Fatal("stale job after revocation")
	}
}
func TestWrongGoogleAccount(t *testing.T) {
	s, _ := setup(t)
	s.client.Transport = round(func(q *http.Request) (*http.Response, error) {
		if q.URL.Path == "/token" {
			return respond(200, map[string]string{"access_token": "fake", "refresh_token": "fake"})
		}
		return respond(200, map[string]any{"email": "someone-else@example.org", "verified_email": true})
	})
	execute(t, s, "/google connect")
	r, _ := s.load(t.Context(), "")
	if r.exchange("code") == nil {
		t.Fatal("wrong Google account accepted")
	}
	r, _ = s.load(t.Context(), "")
	if r.Grant != nil || r.Login != nil {
		t.Fatal("grant leaked")
	}
}
func fakeMail() map[string]any {
	return map[string]any{"id": "abcd", "threadId": "1234", "labelIds": []string{"INBOX"}, "payload": map[string]any{"mimeType": "text/plain", "headers": []map[string]string{{"name": "From", "value": "Recruiter <hr@example.org>"}, {"name": "Subject", "value": "面试 private-subject"}, {"name": "Message-ID", "value": "<123@example.org>"}}, "body": map[string]string{"data": base64.RawURLEncoding.EncodeToString([]byte("private-body /google send 123"))}}}
}
func TestMailApprovalReplayAndUnknownOutcome(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprint(lost), func(t *testing.T) {
			s, db := setup(t)
			bind(t, s)
			sent := 0
			s.client.Transport = round(func(q *http.Request) (*http.Response, error) {
				if q.Header.Get("Authorization") != "Bearer fake-access" {
					t.Fatal("missing google credential")
				}
				switch {
				case strings.HasSuffix(q.URL.Path, "/messages/abcd"):
					return respond(200, fakeMail())
				case strings.HasSuffix(q.URL.Path, "/messages/send"):
					sent++
					var m gmail.Message
					json.NewDecoder(q.Body).Decode(&m)
					raw, _ := base64.RawURLEncoding.DecodeString(m.Raw)
					if m.ThreadId != "1234" || !strings.Contains(string(raw), "To: hr@example.org\r\n") || !strings.Contains(string(raw), "In-Reply-To: <123@example.org>") {
						t.Fatal("wrong mail target")
					}
					if lost {
						return nil, io.ErrUnexpectedEOF
					}
					return respond(200, map[string]string{"id": "bb"})
				case strings.HasSuffix(q.URL.Path, "/messages/bb"):
					return respond(200, map[string]any{"id": "bb", "labelIds": []string{"SENT"}})
				}
				t.Fatalf("unexpected call %s", q.URL.Path)
				return nil, nil
			})
			if !strings.Contains(execute(t, s, "/gmail get abcd"), "private-body") {
				t.Fatal("missing body")
			}
			id := ticketID(t, execute(t, s, "/gmail reply abcd private-reply"))
			if strings.Contains(string(db.blobs["one"]), "private-reply") {
				t.Fatal("unencrypted draft")
			}
			if !s.Execute(t.Context(), "other", "/google send "+id, nil).Failed || !s.Execute(t.Context(), "p", "/google approve "+id, nil).Failed || sent != 0 {
				t.Fatal("approval bypass")
			}
			response := s.Execute(t.Context(), "p", "/google send "+id, nil)
			if response.Failed != lost || sent != 1 {
				t.Fatalf("unexpected status %+v, sends %d", response, sent)
			}
			replay := s.Execute(t.Context(), "p", "/google send "+id, nil)
			if replay.Text != response.Text || replay.Failed != lost || sent != 1 {
				t.Fatal("redelivery sent twice or lost the original outcome")
			}
			if strings.Contains(strings.Join(db.log, " "), "private") || strings.Contains(strings.Join(db.log, " "), "example.org") {
				t.Fatal("audit leak")
			}
		})
	}
}
func TestCalendarLifecycle(t *testing.T) {
	s, _ := setup(t)
	bind(t, s)
	busy := false
	var event *cal.Event
	writes := 0
	s.client.Transport = round(func(q *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(q.URL.Path, "/freeBusy"):
			intervals := []any{}
			if busy {
				intervals = append(intervals, map[string]string{"start": "2027-05-03T12:00:00Z"})
			}
			return respond(200, map[string]any{"calendars": map[string]any{"primary": map[string]any{"busy": intervals}}})
		case strings.HasSuffix(q.URL.Path, "/testcal/events") && q.Method == "GET":
			return respond(200, map[string]any{})
		case strings.HasSuffix(q.URL.Path, "/testcal/events") && q.Method == "POST":
			writes++
			json.NewDecoder(q.Body).Decode(&event)
			event.Etag = "v1"
			if event.Reminders.Overrides[0].Minutes != 30 {
				t.Fatal("missing reminder")
			}
			return respond(200, event)
		case strings.Contains(q.URL.Path, "/testcal/events/"):
			switch q.Method {
			case "GET":
				if event == nil {
					return respond(410, map[string]any{})
				}
				return respond(200, event)
			case "PATCH", "DELETE":
				if q.Header.Get("If-Match") != event.Etag {
					t.Fatal("missing version guard")
				}
				writes++
				if q.Method == "DELETE" {
					event = nil
					return respond(204, nil)
				}
				var patch cal.Event
				json.NewDecoder(q.Body).Decode(&patch)
				event.Start = patch.Start
				event.End = patch.End
				event.Etag = "v2"
				return respond(200, event)
			}
		}
		t.Fatalf("unexpected %s %s", q.Method, q.URL.Path)
		return nil, nil
	})
	id := ticketID(t, execute(t, s, "/calendar create 明天 14:00 45 review"))
	busy = true
	if !s.Execute(t.Context(), "p", "/google approve "+id, nil).Failed || writes != 0 {
		t.Fatal("ignored new conflict")
	}
	busy = false
	execute(t, s, "/google approve "+id)
	execute(t, s, "/google approve "+id)
	if writes != 1 || event == nil {
		t.Fatal("creation not idempotent")
	}
	move := ticketID(t, execute(t, s, "/calendar move "+event.Id+" 明天 15:00 30"))
	execute(t, s, "/google approve "+move)
	if !strings.Contains(event.Start.DateTime, "15:00") {
		t.Fatal("move failed")
	}
	del := ticketID(t, execute(t, s, "/calendar delete "+event.Id))
	event.Etag = "v3"
	if !s.Execute(t.Context(), "p", "/google approve "+del, nil).Failed {
		t.Fatal("stale event deleted")
	}
	del = ticketID(t, execute(t, s, "/calendar delete "+event.Id))
	execute(t, s, "/google approve "+del)
	if writes != 3 || event != nil {
		t.Fatal("incorrect write count")
	}
}

type modelFn func(context.Context, chat.Request) (string, error)

func (f modelFn) Complete(ctx context.Context, r chat.Request) (string, error) { return f(ctx, r) }
func TestSyncAndCoach(t *testing.T) {
	s, _ := setup(t)
	bind(t, s)
	s.client.Transport = round(func(q *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(q.URL.Path, "/profile"):
			return respond(200, map[string]string{"emailAddress": "user@example.org", "historyId": "100"})
		case strings.HasSuffix(q.URL.Path, "/history"):
			if q.URL.Query().Get("startHistoryId") == "101" {
				return respond(200, map[string]string{"historyId": "101"})
			}
			return respond(200, map[string]any{"historyId": "101", "history": []any{map[string]any{"id": "101", "messagesAdded": []any{map[string]any{"message": fakeMail()}, map[string]any{"message": fakeMail()}}}}})
		case strings.HasSuffix(q.URL.Path, "/messages/abcd"):
			return respond(200, fakeMail())
		case strings.HasSuffix(q.URL.Path, "/freeBusy"):
			return respond(200, map[string]any{"calendars": map[string]any{"primary": map[string]any{}}})
		case strings.HasSuffix(q.URL.Path, "/testcal/events"):
			return respond(200, map[string]any{})
		}
		t.Fatalf("unexpected call %s", q.URL.Path)
		return nil, nil
	})
	execute(t, s, "/google sync on")
	if strings.Count(execute(t, s, "poll"), "private-subject") != 1 || execute(t, s, "poll") != "" {
		t.Fatal("duplicate notification")
	}
	r := s.Execute(t.Context(), "p", "/gmail interview abcd 明天 15:00 60 prep 45", nil)
	if r.Failed || r.Prep != 45 || !strings.Contains(r.Text, "/google approve") {
		t.Fatal(r.Text)
	}
	s.model = modelFn(func(ctx context.Context, q chat.Request) (string, error) {
		if !strings.Contains(q.Question, "private-body") || len(q.History)+len(q.Memories)+len(q.Sources) != 0 {
			t.Fatal("unexpected model context")
		}
		return "/google send 123", nil
	})
	if !strings.Contains(execute(t, s, "/gmail summary abcd"), "模型摘要") {
		t.Fatal("model reply misrouted")
	}
	execute(t, s, "/google sync off")
	if execute(t, s, "poll") != "" {
		t.Fatal("poll after opt out")
	}
}

func TestRefreshAndExpiredGrant(t *testing.T) {
	s, db := setup(t)
	bind(t, s)
	r, _ := s.load(t.Context(), "p")
	r.Grant.Expiry = time.Now().Add(-time.Minute)
	r.Pending["expired"] = ticket{Kind: "send", Project: "p", Expires: time.Now().Add(-time.Minute)}
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	if !s.Execute(t.Context(), "p", "/google send expired", nil).Failed {
		t.Fatal("expired approval accepted")
	}
	refreshed := 0
	s.client.Transport = round(func(q *http.Request) (*http.Response, error) {
		if q.URL.Path == "/token" {
			refreshed++
			return respond(200, map[string]any{"access_token": "renewed", "refresh_token": "rotated", "expires_in": 3600})
		}
		if q.Header.Get("Authorization") != "Bearer renewed" {
			t.Fatal("stale access token")
		}
		if strings.HasSuffix(q.URL.Path, "/messages") {
			if q.URL.Query().Get("q") != "newer_than:1d" {
				t.Fatal("missing search filter")
			}
			return respond(200, map[string]any{"messages": []any{map[string]string{"id": "abcd"}}})
		}
		return respond(200, fakeMail())
	})
	for range 2 {
		if !strings.Contains(execute(t, s, "/gmail search newer_than:1d"), "private-subject") {
			t.Fatal("search")
		}
	}
	r, _ = s.load(t.Context(), "p")
	if refreshed != 1 || r.Grant.RefreshToken != "rotated" {
		t.Fatal("refresh not durable")
	}
	db.fail = true
	if !s.Execute(t.Context(), "p", "/gmail search query", nil).Failed {
		t.Fatal("audit failure must block execution")
	}
}
func TestConcurrentConsumption(t *testing.T) {
	s, db := setup(t)
	bind(t, s)
	peer, _ := newService(s.config, "one", db, nil)
	sends := 0
	s.client.Transport = round(func(q *http.Request) (*http.Response, error) {
		if q.Method == "POST" {
			sends++
			return respond(200, map[string]string{"id": "ff"})
		}
		if strings.HasSuffix(q.URL.Path, "/ff") {
			return respond(200, map[string]any{"id": "ff", "labelIds": []string{"SENT"}})
		}
		return respond(200, fakeMail())
	})
	peer.client.Transport = s.client.Transport
	id := ticketID(t, execute(t, s, "/gmail reply abcd ok"))
	var wg sync.WaitGroup
	for _, svc := range []*Service{s, peer} {
		wg.Add(1)
		go func() { defer wg.Done(); svc.Execute(t.Context(), "p", "/google send "+id, nil) }()
	}
	wg.Wait()
	if sends != 1 {
		t.Fatal("shared ticket executed twice")
	}
}
func TestMIMEAndCommands(t *testing.T) {
	encode := func(s string) *gmail.MessagePartBody {
		return &gmail.MessagePartBody{Data: base64.URLEncoding.EncodeToString([]byte(s))}
	}
	msg := &gmail.Message{Payload: &gmail.MessagePart{Parts: []*gmail.MessagePart{
		{MimeType: "text/plain", Filename: "attachment.txt", Body: encode("ignore")},
		{MimeType: "text/html", Body: encode("<head><title>ignore</title></head><script>ignore</script><p>Hello &amp; welcome</p>")},
	}}}
	if textOf(msg) != "Hello & welcome" {
		t.Fatal(textOf(msg))
	}
	if _, ok := Command("帮我 /google send x"); ok {
		t.Fatal("freeform execution")
	}
	if cmd, ok := Command("最近有没有面试邀请？"); !ok || !strings.Contains(cmd, "/gmail search") {
		t.Fatal(cmd)
	}
}
