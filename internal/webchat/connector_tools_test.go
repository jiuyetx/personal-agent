package webchat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"personal-agent/internal/chat"
)

type fakeGrants struct {
	records map[int64][]grantRecord
}

func (f fakeGrants) connectionList(_ context.Context, owner int64, id string) ([]grantRecord, error) {
	var out []grantRecord
	for _, rec := range f.records[owner] {
		if id == "" || rec.Account.ID == id {
			out = append(out, rec)
		}
	}
	return out, nil
}
func (f fakeGrants) saveConnection(context.Context, int64, grantRecord) error   { return nil }
func (f fakeGrants) deleteConnection(context.Context, int64, grantRecord) error { return nil }

func googleFixture(t *testing.T, owner int64, kinds ...string) *server {
	t.Helper()
	var records []grantRecord
	for i, kind := range kinds {
		email := fmt.Sprintf("user%d@example.com", i)
		if kind == "gmail" {
			email = "me@gmail.com"
		}
		records = append(records, grantRecord{
			Account:  linkedAccount{Kind: kind, ID: fmt.Sprintf("%032x", i+1), Email: email, Mode: "read"},
			Token:    &oauth2.Token{AccessToken: "fake-token", Expiry: time.Now().Add(time.Hour)},
			Epoch:    "epoch",
			ClientID: "google-client",
		})
	}
	s := testServer(t, &fakeStore{}, "")
	s.googleApps = &googlePlugin{
		db:     fakeGrants{records: map[int64][]grantRecord{owner: records}},
		client: client(5 * time.Second),
		key:    []byte("0123456789abcdef0123456789abcdef"),
		config: oauth2.Config{ClientID: "google-client", ClientSecret: "secret",
			RedirectURL: testOrigin + googleCallbackPath, Endpoint: oauth2.Endpoint{}},
		flows: map[string]googleFlow{}, previews: map[string]mailPreview{}, active: map[int64]bool{}, watches: map[mailWatch]bool{},
	}
	return s
}

func fakeGoogleAPI(t *testing.T, s *server) {
	t.Helper()
	s.googleApps.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		body := "{}"
		switch {
		case strings.HasPrefix(r.URL.Path, "/gmail/v1/users/me/messages/"):
			body = `{"id":"abc123","threadId":"t1","snippet":"Lunch tomorrow?","internalDate":"1735000000000","labelIds":["INBOX","UNREAD"],` +
				`"payload":{"mimeType":"text/plain","headers":[{"name":"From","value":"Alice <alice@example.com>"},{"name":"Subject","value":"Lunch?"},{"name":"Message-ID","value":"<m1@example.com>"}]}}`
		case strings.Contains(r.URL.Path, "/gmail/v1/users/me/messages"):
			body = `{"messages":[{"id":"abc123","threadId":"t1"}],"resultSizeEstimate":1}`
		case strings.Contains(r.URL.Path, "/calendar/v3/calendars/primary/events"):
			body = `{"items":[{"id":"e1","summary":"Team sync","start":{"dateTime":"2026-12-28T14:00:00+08:00"},"end":{"dateTime":"2026-12-28T15:00:00+08:00"},"location":"Room 4"}]}`
		default:
			t.Errorf("unexpected google request %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)),
			Header: http.Header{"Content-Type": {"application/json"}}}, nil
	})
}

func runTool(t *testing.T, tools []chat.Tool, name, args string) string {
	t.Helper()
	for _, tool := range tools {
		if tool.Name == name {
			out, err := tool.Run(context.Background(), json.RawMessage(args))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return out
		}
	}
	t.Fatalf("tool %s missing", name)
	return ""
}

func TestGoogleConnectorTools(t *testing.T) {
	s := googleFixture(t, 1001, "gmail", "calendar")
	fakeGoogleAPI(t, s)
	tools := s.agentTools(1001, randomID(), false)
	names := map[string]bool{}
	for _, tool := range tools {
		names[tool.Name] = true
	}
	for _, want := range []string{"google_accounts", "gmail_search", "gmail_read", "gmail_digest", "google_calendar"} {
		if !names[want] {
			t.Fatal("missing tool", want)
		}
	}

	accounts := runTool(t, tools, "google_accounts", `{}`)
	if !strings.Contains(accounts, "me@gmail.com") || !strings.Contains(accounts, "00000000000000000000000000000001") {
		t.Fatal(accounts)
	}

	mail := runTool(t, tools, "gmail_search", `{"query":"is:unread"}`)
	if !strings.Contains(mail, "abc123") || !strings.Contains(mail, "Alice") || !strings.Contains(mail, "Lunch?") || !strings.Contains(mail, "unread") {
		t.Fatal(mail)
	}

	read := runTool(t, tools, "gmail_read", `{"id":"abc123"}`)
	if !strings.Contains(read, "Lunch tomorrow?") || !strings.Contains(read, "alice@example.com") {
		t.Fatal(read)
	}

	ios := s.agentTools(1001, randomID(), true)
	classified := runTool(t, ios, "gmail_search", `{"query":"is:unread"}`)
	detail := runTool(t, ios, "gmail_read", `{"id":"abc123"}`)
	if !strings.Contains(classified, "category=其他,priority=中") || !strings.Contains(detail, "priority: 中") ||
		strings.Contains(mail, "priority=") || strings.Contains(read, "priority:") {
		t.Fatal("iOS triage fields must be scoped to iOS chats", classified, detail)
	}

	digest := runTool(t, tools, "gmail_digest", `{"hours":24}`)
	if !strings.Contains(digest, "Gmail digest, last 24 hours: 1 messages") ||
		!strings.Contains(digest, "## 其他 (1)") || !strings.Contains(digest, "abc123") {
		t.Fatal(digest)
	}

	agenda := runTool(t, tools, "google_calendar", `{}`)
	if !strings.Contains(agenda, "Team sync") || !strings.Contains(agenda, "Room 4") {
		t.Fatal(agenda)
	}
}

func TestGoogleConnectorToolsIsolation(t *testing.T) {
	s := googleFixture(t, 1001, "gmail")
	fakeGoogleAPI(t, s)
	tools := s.agentTools(1002, randomID(), false)
	out := runTool(t, tools, "google_accounts", `{}`)
	if !strings.Contains(out, "No Google accounts") {
		t.Fatal(out)
	}
	if _, err := toolByName(t, tools, "gmail_search").Run(context.Background(), json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "no gmail account") {
		t.Fatal("cross-owner search", err)
	}
}

func TestGoogleConnectorAmbiguousAccount(t *testing.T) {
	s := googleFixture(t, 1001, "gmail", "gmail")
	fakeGoogleAPI(t, s)
	tools := s.agentTools(1001, randomID(), false)
	_, err := toolByName(t, tools, "gmail_search").Run(context.Background(), json.RawMessage(`{}`))
	if err == nil || !strings.Contains(err.Error(), "multiple gmail accounts") {
		t.Fatal(err)
	}
	out, err := toolByName(t, tools, "google_accounts").Run(context.Background(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "00000000000000000000000000000002") {
		t.Fatal(out)
	}
}
