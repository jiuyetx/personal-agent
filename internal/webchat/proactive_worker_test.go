package webchat

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"
)

func TestProactiveWorkerOptInAndSlot(t *testing.T) {
	t.Setenv("WEBCHAT_PROACTIVE_OWNERS", "")
	if got := proactiveOwners(); len(got) != 0 {
		t.Fatalf("empty opt-in enabled %v", got)
	}
	t.Setenv("WEBCHAT_PROACTIVE_OWNERS", "44,bad")
	if got := proactiveOwners(); len(got) != 0 {
		t.Fatalf("invalid opt-in enabled %v", got)
	}
	t.Setenv("WEBCHAT_PROACTIVE_OWNERS", "44, 45, 44")
	if got := proactiveOwners(); !slices.Equal(got, []int64{44, 45}) {
		t.Fatalf("opt-in parsed as %v", got)
	}
	s := testServer(t, nil, "")
	if !s.initBG() {
		t.Fatal("background worker unavailable")
	}
	s.bgSem <- struct{}{}
	s.withProactiveSlot(t.Context(), func(context.Context) { t.Error("ran while foreground reserve was occupied") })
	<-s.bgSem
	called := false
	s.withProactiveSlot(t.Context(), func(ctx context.Context) {
		called = true
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > proactiveTimeout {
			t.Errorf("unexpected deadline: %v", deadline)
		}
	})
	if !called || len(s.bgSem) != 0 {
		t.Fatal("worker did not release the slot")
	}
}

func TestProactiveWorkerCalendarOverlap(t *testing.T) {
	now := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	events := []agendaRow{
		{ID: "first", Start: now.Add(time.Hour).Format(time.RFC3339), End: now.Add(2 * time.Hour).Format(time.RFC3339)},
		{ID: "second", Start: now.Add(90 * time.Minute).Format(time.RFC3339), End: now.Add(3 * time.Hour).Format(time.RFC3339)},
		{ID: "third", Start: now.Add(3 * time.Hour).Format(time.RFC3339), End: now.Add(4 * time.Hour).Format(time.RFC3339)},
		{ID: "all-day", Start: "2027-01-03", End: "2027-01-04", AllDay: true},
	}
	if !proactiveEventsOverlap(events[0], events[1]) || proactiveEventsOverlap(events[1], events[2]) {
		t.Fatal("overlap must use half-open event intervals")
	}
	page := agendaPage{Items: events}
	ids := []string{"first", "second"}
	got, ok := proactiveReschedule("fixture", now, page, ids)
	if !ok || got.EventID != "second" || got.Start != now.Add(4*time.Hour).Format(time.RFC3339) ||
		got.End != now.Add(330*time.Minute).Format(time.RFC3339) {
		t.Fatalf("draft did not preserve duration in a free slot: %+v", got)
	}
	page.Next = "another page"
	if _, ok := proactiveReschedule("fixture", now, page, ids); ok {
		t.Fatal("proposed a slot from an incomplete calendar")
	}
}

func TestProactiveWorkerOnlyOffersReadTools(t *testing.T) {
	s := testServer(t, nil, "")
	s.googleApps = newGooglePlugin(Config{}, nil)
	got := map[string]bool{}
	for _, tool := range s.proactiveDraftTools(44) {
		if !tool.ReadOnly || tool.Name != "memory_search" && tool.Name != "google_calendar" {
			t.Fatalf("unexpected proactive tool: %s", tool.Name)
		}
		got[tool.Name] = true
	}
	if !got["memory_search"] || !got["google_calendar"] {
		t.Fatalf("missing proactive read tools: %v", got)
	}
}

func TestProactiveWorkerCommitPostgres(t *testing.T) {
	socket := os.Getenv("WEBCHAT_TEST_SOCKET")
	if socket == "" {
		t.Skip("run deploy/check-webchat.sh to provision disposable PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	dsn := "host=" + socket + " port=55179 sslmode=disable "
	admin, err := pgx.Connect(ctx, dsn+"user=postgres dbname=postgres")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	var roleExists bool
	if err := admin.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname='pa_webchat')").Scan(&roleExists); err != nil {
		t.Fatal(err)
	}
	if !roleExists {
		if _, err := admin.Exec(ctx, "CREATE ROLE pa_webchat LOGIN"); err != nil {
			t.Fatal(err)
		}
		defer admin.Exec(context.Background(), "DROP ROLE pa_webchat")
	}
	name := "pa_webchat_proactiveworker" + randomID()[:8]
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(context.Background(), "DROP DATABASE "+name)
	migrator, err := pgx.Connect(ctx, dsn+"user=postgres dbname="+name)
	if err != nil {
		t.Fatal(err)
	}
	defer migrator.Close(context.Background())
	if err := ApplyMigrations(ctx, migrator); err != nil {
		t.Fatal(err)
	}
	st, err := openStore(ctx, dsn+"user=pa_webchat pool_max_conns=4 dbname="+name, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer st.db.Close()

	for i, fixture := range []struct {
		name   string
		revoke bool
	}{
		{"StoresTaintedDraft", false},
		{"DisconnectDuringRead", true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			owner := int64(9271 + i)
			s := testServer(t, st, "")
			s.googleApps = newGooglePlugin(Config{GoogleClientID: "fixture"}, st)
			rec := grantRecord{
				Account:  linkedAccount{ID: randomID(), Kind: "calendar", Mode: "manage"},
				Token:    &oauth2.Token{AccessToken: "fixture"},
				Epoch:    randomID(),
				ClientID: "fixture",
			}
			if err := st.saveConnection(t.Context(), owner, rec); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			date := func(minutes int) map[string]string {
				return map[string]string{"dateTime": now.Add(time.Duration(minutes) * time.Minute).Format(time.RFC3339)}
			}
			payload, err := json.Marshal(map[string]any{"items": []map[string]any{
				{"id": "first", "start": date(60), "end": date(120)},
				{"id": "second", "start": date(90), "end": date(150)},
			}})
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			s.googleApps.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodGet {
					t.Errorf("non-read-only connector request: %s", r.Method)
				}
				if fixture.revoke && calls == 2 {
					rows, err := st.connectionList(r.Context(), owner, rec.Account.ID)
					if err != nil || len(rows) != 1 {
						t.Fatalf("resolve current grant: %d, %v", len(rows), err)
					}
					if err := st.deleteConnection(r.Context(), owner, rows[0]); err != nil {
						t.Fatal(err)
					}
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(bytes.NewReader(payload)), Request: r}, nil
			})
			t.Setenv("WEBCHAT_PROACTIVE_OWNERS", "")
			if err := s.enqueueCalendarConflicts(t.Context(), owner, rec); err != nil {
				t.Fatal(err)
			}
			s.runProactive(t.Context())
			if calls != 0 {
				t.Fatal("default-off worker contacted the connector")
			}
			t.Setenv("WEBCHAT_PROACTIVE_OWNERS", strconv.FormatInt(owner, 10))
			if err := s.enqueueCalendarConflicts(t.Context(), owner, rec); err != nil {
				t.Fatal(err)
			}
			s.runProactive(t.Context())
			if calls != 2 {
				t.Fatalf("connector read count = %d, want a scan and a read at claim", calls)
			}
			actions, err := st.actionList(t.Context(), owner)
			if err != nil {
				t.Fatal(err)
			}
			if !fixture.revoke {
				if len(actions) != 1 || actions[0].Status != "pending" || !actions[0].Tainted ||
					actions[0].Kind != "calendar_update" {
					t.Fatalf("expected pending tainted calendar draft: %+v", actions)
				}
				return
			}
			if len(actions) != 0 {
				t.Fatalf("disconnect allowed a draft: %+v", actions)
			}
		})
	}
	t.Run("MailAlertQueuesReply", func(t *testing.T) {
		const owner = 9273
		t.Setenv("WEBCHAT_PROACTIVE_OWNERS", "9273")
		s := testServer(t, st, "http://localhost")
		s.googleApps = newGooglePlugin(Config{GoogleClientID: "fixture"}, st)
		rec := grantRecord{
			Account:  linkedAccount{ID: randomID(), Kind: "gmail", Mode: "manage"},
			Token:    &oauth2.Token{AccessToken: "fixture"},
			Epoch:    randomID(),
			ClientID: "fixture",
		}
		if err := st.saveConnection(t.Context(), owner, rec); err != nil {
			t.Fatal(err)
		}
		s.googleApps.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			if r.Method != "GET" || !strings.HasSuffix(r.URL.Path, "/messages/abc1") {
				t.Errorf("unexpected Gmail request: %s %s", r.Method, r.URL.Path)
			}
			return fakeGoogle(`{"id":"abc1","threadId":"ff11","snippet":"Urgent action required","labelIds":["INBOX","UNREAD","IMPORTANT"],"payload":{"mimeType":"text/plain","body":{"data":"SGVsbG8"},"headers":[{"name":"Subject","value":"Urgent action required"},{"name":"From","value":"reply@example.test"},{"name":"Message-ID","value":"<sample@example.test>"}]}}`), nil
		})
		s.model.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			var req struct {
				Tools    []ollamaTool `json:"tools"`
				Messages []message    `json:"messages"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				return nil, err
			}
			if len(req.Tools) != 2 {
				t.Errorf("unexpected tool count: %d", len(req.Tools))
			}
			if len(req.Messages) < 2 || !strings.Contains(req.Messages[1].Content, untrustedDataOpenTag) {
				t.Error("mail excerpt missing the untrusted-data boundary")
			}
			return fakeGoogle(`{"message":{"role":"assistant","content":"{\"body\":\"收到，我会查看。\"}"},"done":true}`), nil
		})
		s.queueProactiveMail(owner, rec.Account.ID, mailAlerts{IDs: []string{"abc1"}, epoch: rec.Epoch})
		s.bgWG.Wait()
		actions, err := st.actionList(t.Context(), owner)
		if err != nil || len(actions) != 1 || actions[0].Kind != "gmail_reply" ||
			!actions[0].Tainted || actions[0].Status != "pending" {
			t.Fatalf("expected one pending tainted reply draft, got %+v %v", actions, err)
		}
		_, action, _, err := st.actionGet(t.Context(), owner, actions[0].ID)
		if err != nil || action.To != "reply@example.test" || action.Thread != "ff11" || action.Body != "收到，我会查看。" {
			t.Fatalf("reply did not retain its verified original recipient/thread and draft: %+v %v", action, err)
		}
	})
}
