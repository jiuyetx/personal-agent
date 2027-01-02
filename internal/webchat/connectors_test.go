package webchat

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

type unitGrants map[int64]map[string]grantRecord

func (m unitGrants) connectionList(_ context.Context, owner int64, id string) ([]grantRecord, error) {
	var out []grantRecord
	for key, g := range m[owner] {
		if id == "" || id == key {
			out = append(out, g)
		}
	}
	return out, nil
}
func (m unitGrants) saveConnection(_ context.Context, owner int64, g grantRecord) error {
	if m[owner] == nil {
		m[owner] = map[string]grantRecord{}
	}
	m[owner][g.Account.ID] = g
	return nil
}
func (m unitGrants) deleteConnection(_ context.Context, owner int64, g grantRecord) error {
	delete(m[owner], g.Account.ID)
	return nil
}

func connectorCall(h http.Handler, token, op string, payload any) *httptest.ResponseRecorder {
	data, _ := json.Marshal(payload)
	path := "/v1/connectors/" + op
	method := "POST"
	if op == "accounts" {
		method = "GET"
	}
	req := httptest.NewRequest(method, testOrigin+path, strings.NewReader(string(data)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", testOrigin)
	if token != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		req.Header.Set("X-Webchat-Session", sessionTag(req))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}
func fakeGoogle(body string) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestGoogleConnectorAuthorization(t *testing.T) {
	s := testServer(t, nil, "")
	a, b := signIn(s, 301), signIn(s, 302)
	sameUser := signIn(s, 301)
	h := s.routes()
	if connectorCall(h, "", "accounts", nil).Code != 401 || connectorCall(h, a, "accounts", nil).Code != 501 {
		t.Fatal("disabled connector")
	}
	grants := unitGrants{}
	g := newGooglePlugin(Config{Key: make([]byte, 32), GoogleClientID: "client-test", GoogleSecret: "client-secret", Origin: testOrigin}, grants)
	s.googleApps = g
	if request(h, "GET", "/v1/connectors/accounts", "", a).Code != 401 {
		t.Fatal("missing session binding")
	}
	emails := []string{"one@example.test", "two@example.test", "one@example.test"}
	modes := []string{"read", "manage", "manage"}
	for i, kind := range []string{"gmail", "gmail", "calendar"} {
		start := connectorCall(h, a, "connect", map[string]string{"kind": kind, "mode": modes[i]})
		var auth struct{ URL, Flow string }
		if start.Code != 200 || json.Unmarshal(start.Body.Bytes(), &auth) != nil || auth.Flow == "" {
			t.Fatal("start", start.Code)
		}
		loc, e := url.Parse(auth.URL)
		if e != nil || loc.Host != "accounts.google.com" || loc.Query().Get("state") != auth.Flow || loc.Query().Get("code_challenge_method") != "S256" ||
			loc.Query().Get("redirect_uri") != testOrigin+googleCallbackPath {
			t.Fatal("auth URL")
		}
		scopes := loc.Query().Get("scope")
		if len(strings.Fields(scopes)) != 2 || !slices.Contains(strings.Fields(scopes), connectorScope(kind, modes[i])) {
			t.Fatal("scope")
		}
		g.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Host {
			case "oauth2.googleapis.com":
				if r.FormValue("code_verifier") == "" || r.FormValue("code") != "test-code" {
					t.Fatal("PKCE")
				}
				return fakeGoogle(fmt.Sprintf(`{"access_token":"access-example","refresh_token":"refresh-example","expires_in":3600,"token_type":"Bearer","scope":%q}`, scopes)), nil
			case "www.googleapis.com":
				if r.Header.Get("Authorization") != "Bearer access-example" {
					t.Fatal("token")
				}
				return fakeGoogle(fmt.Sprintf(`{"verified_email":true,"email":%q}`, emails[i])), nil
			default:
				t.Fatal("unknown oauth endpoint", r.URL.Host)
				return nil, nil
			}
		})
		cb := func(state string) *httptest.ResponseRecorder {
			return request(h, "GET", googleCallbackPath+"?state="+state+"&code=test-code", "", "")
		}
		if cb("wrong").Code != 403 {
			t.Fatal("wrong state")
		}
		res := cb(auth.Flow)
		callback, e := url.Parse(res.Header().Get("Location"))
		if e != nil || res.Code != 303 || callback.Scheme != "personalagent-connectors" || callback.Query().Get("ticket") == "" || strings.Contains(callback.String(), "test-code") {
			t.Fatal("redirect")
		}
		if cb(auth.Flow).Code != 403 {
			t.Fatal("callback replay")
		}
		args := map[string]string{"ticket": callback.Query().Get("ticket"), "flow": auth.Flow}
		for _, other := range []string{b, sameUser} {
			if connectorCall(h, other, "finish", args).Code != 403 {
				t.Fatal("wrong session")
			}
		}
		row := connectorCall(h, a, "finish", args)
		if row.Code != 200 || strings.Contains(row.Body.String(), "example\"") || strings.Contains(row.Body.String(), "Token") {
			t.Fatal("finish", row.Code, row.Body.String())
		}
		if connectorCall(h, a, "finish", args).Code != 403 {
			t.Fatal("finish replay")
		}
	}
	list := connectorCall(h, a, "accounts", nil)
	if len(grants[301]) != 3 || strings.Contains(list.Body.String(), "refresh-example") || strings.Contains(list.Body.String(), "access-example") {
		t.Fatal("grants")
	}
	if strings.TrimSpace(connectorCall(h, b, "accounts", nil).Body.String()) != "[]" {
		t.Fatal("account leak")
	}
	for id, row := range grants[301] {
		if row.Account.Mode == "read" && connectorCall(h, a, "prepare", map[string]string{"account": id}).Code != 403 {
			t.Fatal("read-only")
		}
		if row.Account.Kind == "calendar" && connectorCall(h, a, "list", map[string]string{"account": id}).Code != 403 {
			t.Fatal("cross kind")
		}
		if connectorCall(h, b, "disconnect", map[string]string{"account": id}).Code != 404 {
			t.Fatal("owner leak")
		}
		if connectorCall(h, a, "disconnect", map[string]string{"account": id}).Code != 200 {
			t.Fatal("disconnect")
		}
	}
	if len(grants[301]) != 0 {
		t.Fatal("grant retained")
	}
}

func TestConnectorMailAndAgenda(t *testing.T) {
	s := testServer(t, nil, "")
	a, b := signIn(s, 12), signIn(s, 12)
	h := s.routes()
	grants := unitGrants{}
	g := newGooglePlugin(Config{GoogleClientID: "service"}, grants)
	s.googleApps = g
	add := func(kind string) string {
		id := randomID()
		_ = grants.saveConnection(t.Context(), 12, grantRecord{Account: linkedAccount{kind, id, "owner@example.test", "manage"}, ClientID: "service", Epoch: opaque(),
			Token: &oauth2.Token{AccessToken: "synthetic", Expiry: time.Now().Add(time.Hour)}})
		return id
	}
	mailID, calendarID := add("gmail"), add("calendar")
	var sends atomic.Int32
	var created atomic.Int32
	var changed atomic.Bool
	eventID := randomID()
	g.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer synthetic" {
			t.Error("missing auth")
		}
		path := r.URL.Path
		switch {
		case strings.HasSuffix(path, "/messages/send"):
			sends.Add(1)
			var msg struct{ Raw, ThreadID string }
			if json.NewDecoder(r.Body).Decode(&msg) != nil || msg.ThreadID != "ff11" {
				t.Error("reply thread")
			}
			data, _ := base64.RawURLEncoding.DecodeString(msg.Raw)
			if !strings.Contains(string(data), "To: reply@example.test\r\n") || !strings.Contains(string(data), "In-Reply-To: <sample@example.test>") {
				t.Error("reply headers")
			}
			return fakeGoogle(`{"id":"acc1"}`), nil
		case strings.HasSuffix(path, "/messages"):
			if r.URL.Query().Get("q") != "is:starred" || r.URL.Query().Get("pageToken") != "page2" {
				t.Error("query")
			}
			return fakeGoogle(`{"messages":[{"id":"abc1"}],"nextPageToken":"page3"}`), nil
		case strings.HasSuffix(path, "/messages/abc1/modify"):
			data, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(data), "STARRED") {
				t.Error("label")
			}
			changed.Store(true)
			return fakeGoogle(`{"id":"abc1"}`), nil
		case strings.HasSuffix(path, "/messages/abc1"):
			labs := "[]"
			if changed.Load() {
				labs = `["STARRED"]`
			}
			return fakeGoogle(`{"id":"abc1","threadId":"ff11","labelIds":` + labs + `,"internalDate":"1200","payload":{"mimeType":"text/plain","body":{"data":"SGVsbG8"},"headers":[{"name":"Subject","value":"A sample"},{"name":"Reply-To","value":"reply@example.test"},{"name":"Message-ID","value":"<sample@example.test>"}]}}`), nil
		case strings.HasSuffix(path, "/primary/events") && r.Method == "GET":
			return fakeGoogle(`{"items":[{"id":"ev","summary":"Meeting","start":{"date":"2026-08-01"},"end":{"date":"2026-08-02"}},{"id":"gone","status":"cancelled"}]}`), nil
		case strings.HasSuffix(path, "/primary/events") && r.Method == "POST":
			created.Add(1)
			data, _ := io.ReadAll(r.Body)
			if strings.Contains(string(data), "attendees") || !strings.Contains(string(data), eventID) {
				t.Error("payload")
			}
			return fakeGoogle(`{"id":"` + eventID + `"}`), nil
		default:
			t.Error("unexpected path", path)
			return fakeGoogle("{}"), nil
		}
	})
	call := func(op string, in map[string]string, want int) string {
		res := connectorCall(h, a, op, in)
		if res.Code != want {
			t.Errorf("%s got %d want %d", op, res.Code, want)
		}
		return res.Body.String()
	}
	if !strings.Contains(call("list", map[string]string{"account": mailID, "query": "is:starred", "page": "page2"}, 200), "page3") {
		t.Fatal("list")
	}
	if !strings.Contains(call("get", map[string]string{"account": mailID, "id": "abc1"}, 200), "Hello") {
		t.Fatal("get")
	}
	if !strings.Contains(call("modify", map[string]string{"account": mailID, "id": "abc1", "action": "star"}, 200), `"starred":true`) {
		t.Fatal("modify")
	}
	call("modify", map[string]string{"account": mailID, "id": "abc1", "action": "delete"}, 400)
	call("prepare", map[string]string{"account": mailID, "to": "bad\r\nBcc: nobody@example.test", "subject": "test", "body": "hello"}, 400)
	var preview mailPreview
	raw := call("prepare", map[string]string{"account": mailID, "id": "abc1", "to": "reply@example.test", "body": "Thanks"}, 200)
	if json.Unmarshal([]byte(raw), &preview) != nil || preview.Ticket == "" || sends.Load() != 0 {
		t.Fatal("preview")
	}
	send := map[string]string{"account": mailID, "ticket": preview.Ticket}
	if connectorCall(h, b, "send", send).Code != 409 {
		t.Fatal("cross session")
	}
	call("send", send, 200)
	call("send", send, 409)
	if sends.Load() != 1 {
		t.Fatal("duplicate delivery")
	}
	event := map[string]string{"account": calendarID, "start": "2026-08-01T10:00:00Z", "end": "2026-08-01T11:00:00Z"}
	if !strings.Contains(call("events", event, 200), `"all_day":true`) {
		t.Fatal("all-day event")
	}
	event["subject"] = "Unit"
	event["id"] = eventID
	call("createEvent", event, 200)
	event["end"] = event["start"]
	call("createEvent", event, 400)
	if created.Load() != 1 {
		t.Fatal("event created unexpectedly")
	}
}

func TestConnectorRefreshAndUncertainDelivery(t *testing.T) {
	s := testServer(t, nil, "")
	session := signIn(s, 42)
	grants := unitGrants{}
	g := newGooglePlugin(Config{Key: make([]byte, 32), GoogleClientID: "service", GoogleSecret: "test", Origin: testOrigin}, grants)
	s.googleApps = g
	id := randomID()
	rec := grantRecord{Account: linkedAccount{"gmail", id, "test@example.test", "manage"}, ClientID: "service", Epoch: opaque(),
		Token: &oauth2.Token{AccessToken: "expired", RefreshToken: "original", Expiry: time.Now().Add(-time.Hour)}}
	_ = grants.saveConnection(t.Context(), 42, rec)
	var sends, exchanges atomic.Int32
	g.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Host == "oauth2.googleapis.com":
			exchanges.Add(1)
			if r.FormValue("refresh_token") != "original" {
				t.Error("missing refresh token")
			}
			return fakeGoogle(`{"access_token":"renewed","expires_in":3600,"token_type":"Bearer"}`), nil
		case strings.HasSuffix(r.URL.Path, "/messages/send"):
			if r.Header.Get("Authorization") != "Bearer renewed" {
				t.Error("wrong access token")
			}
			sends.Add(1)
			return nil, io.ErrUnexpectedEOF
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			return nil, io.ErrUnexpectedEOF
		}
	})
	h := s.routes()
	body := map[string]string{"account": id, "to": "recipient@example.test", "subject": "test", "body": "message"}
	var preview mailPreview
	res := connectorCall(h, session, "prepare", body)
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &preview) != nil || preview.Ticket == "" {
		t.Fatal("preview", res.Code)
	}
	saved := grants[42][id]
	if saved.Token.RefreshToken != "original" || saved.Token.AccessToken != "renewed" {
		t.Fatal("failed to persist refreshed access")
	}
	send := map[string]string{"account": id, "ticket": preview.Ticket}
	if got := connectorCall(h, session, "send", send); got.Code != 504 {
		t.Fatal("uncertain send", got.Code)
	}
	if got := connectorCall(h, session, "send", send); got.Code != 409 {
		t.Fatal("replay", got.Code)
	}
	if exchanges.Load() != 1 || sends.Load() != 1 {
		t.Fatal("unexpected retry")
	}
	res = connectorCall(h, session, "prepare", body)
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &preview) != nil {
		t.Fatal("preview before reconnect")
	}
	saved.Epoch = opaque()
	grants[42][id] = saved
	send["ticket"] = preview.Ticket
	if connectorCall(h, session, "send", send).Code != 409 || sends.Load() != 1 {
		t.Fatal("preview survived reauthorization")
	}
}

func TestConnectorCalendarFreeSlotsAndEventID(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	ws := time.Date(2027, 1, 2, 9, 0, 0, 0, loc)
	we := time.Date(2027, 1, 2, 18, 0, 0, 0, loc)
	busy := []agendaRow{
		// All-day event should not block timed slots.
		{ID: "allday1", Title: "假期", Start: "2027-01-02", End: "2027-01-03", AllDay: true},
		// Cross-boundary start before window.
		{ID: "ev1", Title: "早会", Start: "2027-01-02T08:30:00+08:00", End: "2027-01-02T10:00:00+08:00"},
		// Overlapping pair (11:00-12:00 and 11:30-12:30) + adjacent (12:30-13:00).
		{ID: "ev2", Title: "评审", Start: "2027-01-02T11:00:00+08:00", End: "2027-01-02T12:00:00+08:00"},
		{ID: "ev3", Title: "午饭", Start: "2027-01-02T11:30:00+08:00", End: "2027-01-02T12:30:00+08:00"},
		{ID: "ev4", Title: "同步", Start: "2027-01-02T12:30:00+08:00", End: "2027-01-02T13:00:00+08:00"},
		// Non-quarter-hour boundaries: 14:10-14:55 and 15:10-18:30 (crosses end).
		{ID: "ev5", Title: "短会", Start: "2027-01-02T14:10:00+08:00", End: "2027-01-02T14:55:00+08:00"},
		{ID: "ev6", Title: "长会", Start: "2027-01-02T15:10:00+08:00", End: "2027-01-02T18:30:00+08:00"},
	}

	// With minDuration=30m: 10:00-11:00 (60m), 13:00-14:10 (70m); 14:55-15:10 (15m) is filtered out.
	slots := calendarFreeSlots(ws, we, busy, 30*time.Minute)
	if len(slots) != 2 {
		t.Fatalf("expected 2 slots >=30m, got %+v", slots)
	}
	if slots[0].DurationMin != 60 || slots[1].DurationMin != 70 {
		t.Fatalf("unexpected durations: %+v", slots)
	}

	// With minDuration=15m: 14:55-15:10 (15m) is included with exact minute precision.
	slots15 := calendarFreeSlots(ws, we, busy, 15*time.Minute)
	if len(slots15) != 3 || slots15[2].DurationMin != 15 {
		t.Fatalf("expected 3 slots >=15m with 15m gap, got %+v", slots15)
	}

	// validCalendarEventID accepts recurring instance IDs and rejects traversal/short IDs.
	for _, okID := range []string{"abcde12345", "ev_20270102T090000Z", "team-sync_01"} {
		if !validCalendarEventID(okID) {
			t.Errorf("validCalendarEventID(%q) = false, want true", okID)
		}
	}
	for _, badID := range []string{"", "1234", "../other", "has space", "bad/slash"} {
		if validCalendarEventID(badID) {
			t.Errorf("validCalendarEventID(%q) = true, want false", badID)
		}
	}
}

func TestConnectorActionKindsValidationAndUncertainPreservesClaimToken(t *testing.T) {
	if actionKindConnector("calendar_update") != "calendar" ||
		actionKindConnector("calendar_cancel") != "calendar" ||
		actionKindConnector("ios_reminder_create") != "ios" ||
		actionKindConnector("gmail_send") != "gmail" {
		t.Fatal("actionKindConnector mapping mismatch")
	}

	if err := validateActionPayload("calendar_update", actionPayload{
		EventID: "ev_20270102T090000Z",
		Title:   "改期评审",
		Start:   "2027-01-02T14:00:00+08:00",
		End:     "2027-01-02T15:00:00+08:00",
	}); err != nil {
		t.Fatalf("valid calendar_update rejected: %v", err)
	}
	if err := validateActionPayload("calendar_cancel", actionPayload{EventID: "ev_20270102T090000Z"}); err != nil {
		t.Fatalf("valid calendar_cancel rejected: %v", err)
	}
	if err := validateActionPayload("ios_reminder_create", actionPayload{
		Title:        "买牛奶",
		DueAt:        "2027-01-02T18:00:00+08:00",
		ReminderList: "生活",
		Notes:        "低脂鲜奶",
	}); err != nil {
		t.Fatalf("valid ios_reminder_create rejected: %v", err)
	}
	if err := validateActionPayload("ios_reminder_create", actionPayload{Title: "bad due", DueAt: "not-rfc3339"}); err == nil {
		t.Fatal("invalid DueAt should be rejected")
	}

	// Executing >90s displays as uncertain while retaining client_claim_token and tainted flag.
	old := time.Now().Add(-2 * time.Minute)
	api := apiActionOf(
		actionRow{ID: randomID(), Kind: "ios_reminder_create", Status: "executing", Summary: "新建提醒", Tainted: true, Created: old, Decided: &old},
		&actionReceipt{ClientClaimToken: "tok123"},
	)
	if api.Status != "uncertain" || !api.Tainted || api.Receipt == nil || api.Receipt.ClientClaimToken != "tok123" {
		t.Fatalf("unexpected uncertain apiAction: %+v", api)
	}
}
