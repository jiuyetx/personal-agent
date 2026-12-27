package webchat

import (
	"encoding/json"
	"net/http"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/oauth2"
)

func TestMailAlerts(t *testing.T) {
	s := testServer(t, nil, "")
	a, b := signIn(s, 11), signIn(s, 22)
	id, calendarID := randomID(), randomID()
	grants := unitGrants{}
	for key, kind := range map[string]string{id: "gmail", calendarID: "calendar"} {
		_ = grants.saveConnection(t.Context(), 11, grantRecord{
			Account: linkedAccount{kind, key, "me@example.test", "read"}, ClientID: "test",
			Token: &oauth2.Token{AccessToken: "test-token"},
		})
	}
	g := newGooglePlugin(Config{GoogleClientID: "test"}, grants)
	s.googleApps = g
	h := s.routes()
	var reads int
	g.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer test-token" {
			t.Fatal("unexpected request")
		}
		switch path.Base(r.URL.Path) {
		case "profile":
			return fakeGoogle(`{"emailAddress":"me@example.test","historyId":"9007199254740993"}`), nil
		case "history":
			if r.URL.Query().Get("historyTypes") != "messageAdded" {
				t.Fatal("wrong history type")
			}
			switch r.URL.Query().Get("startHistoryId") {
			case "1":
				res := fakeGoogle(`{"error":{"code":404}}`)
				res.StatusCode = 404
				return res, nil
			case "9007199254740993":
				return fakeGoogle(`{"historyId":"9007199254741099","nextPageToken":"more","history":[
                    {"id":"9007199254740997","messagesAdded":[{"message":{"id":"a"}},{"message":{"id":"a"}},{"message":{"id":"b"}}]},
                    {"id":"9007199254741011","messagesAdded":[{"message":{"id":"c"}},{"message":{"id":"d"}},{"message":{"id":"e"}},{"message":{"id":"f"}}]}
                ]}`), nil
			case "9007199254741011":
				return fakeGoogle(`{"historyId":"9007199254741099"}`), nil
			case "5":
				return fakeGoogle(`{"historyId":"9","history":[{"id":"7","messagesAdded":[{"message":{"id":"fa"}}]}]}`), nil
			}
		case "a", "b", "c", "d", "e", "f", "fa":
			key := path.Base(r.URL.Path)
			if key == "f" || key == "fa" {
				res := fakeGoogle(`{}`)
				res.StatusCode = 404
				if key == "fa" {
					res.StatusCode = 503
				}
				return res, nil
			}
			labels := []string{"INBOX", "UNREAD"}
			subject := "面试邀请"
			switch key {
			case "a":
				reads++
			case "b":
				labels = []string{"INBOX"}
			case "c":
				labels = []string{"UNREAD"}
			case "d":
				labels = append(labels, "CATEGORY_PROMOTIONS", "IMPORTANT")
				subject = "Special offer"
			case "e":
				subject = "周报"
			}
			data, _ := json.Marshal(map[string]any{"id": key, "labelIds": labels, "snippet": "private",
				"payload": map[string]any{"headers": []map[string]string{{"name": "Subject", "value": subject}}}})
			return fakeGoogle(string(data)), nil
		}
		t.Fatal("unexpected google request", r.URL)
		return nil, nil
	})
	for _, tc := range []struct {
		token, key, cursor string
		code               int
	}{
		{"", id, "", 401}, {b, id, "", 404}, {a, calendarID, "", 403}, {a, id, "invalid", 400}, {a, id, "0", 400}, {a, id, "5", 502},
	} {
		res := connectorCall(h, tc.token, "alerts", map[string]string{"account": tc.key, "cursor": tc.cursor})
		if res.Code != tc.code || strings.Contains(res.Body.String(), "cursor") {
			t.Fatalf("status %d, want %d: %s", res.Code, tc.code, res.Body)
		}
	}
	call := func(cursor string) mailAlerts {
		t.Helper()
		res := connectorCall(h, a, "alerts", map[string]string{"account": id, "cursor": cursor, "action": "watch"})
		var batch mailAlerts
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &batch) != nil || batch.IDs == nil || strings.Contains(res.Body.String(), "private") {
			t.Fatal(res.Code, res.Body)
		}
		return batch
	}
	start := call("")
	if start.Cursor != "9007199254740993" || len(start.IDs) != 0 || start.Reset {
		t.Fatal(start)
	}
	batch := call(start.Cursor)
	if batch.Cursor != "9007199254741011" || !slices.Equal(batch.IDs, []string{"a"}) || reads != 1 {
		t.Fatal(batch, reads)
	}
	if end := call(batch.Cursor); end.Cursor != "9007199254741099" || len(end.IDs) != 0 {
		t.Fatal(end)
	}
	if reset := call("1"); !reset.Reset || reset.Cursor != start.Cursor || len(reset.IDs) > 0 {
		t.Fatal(reset)
	}
	res := connectorCall(h, a, "get", map[string]string{"account": id, "id": "a"})
	var row mailRow
	if json.Unmarshal(res.Body.Bytes(), &row) != nil || row.Category != "求职" || row.Priority != "高" {
		t.Fatal(res.Body)
	}
	release, ok := g.reserveConnector(11, "alerts", id)
	if !ok {
		t.Fatal("could not reserve watch")
	}
	defer release()
	if connectorCall(h, a, "alerts", map[string]string{"account": id}).Code != 429 || connectorCall(h, a, "accounts", nil).Code != 200 {
		t.Fatal("watch must not block interactive operations or allow duplicate watches")
	}
}

func TestMailWatchWaitsForChangeAndStopsOnDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testServer(t, nil, "")
		token := signIn(s, 11)
		id := randomID()
		grants := unitGrants{11: {id: {
			Account: linkedAccount{"gmail", id, "me@example.test", "read"}, ClientID: "test",
			Token: &oauth2.Token{AccessToken: "test-token"},
		}}}
		g := newGooglePlugin(Config{GoogleClientID: "test"}, grants)
		s.googleApps = g
		h := s.routes()
		calls := 0
		g.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 4 {
				// The account is disconnected while a history read is in flight.
				if res := connectorCall(h, token, "disconnect", map[string]string{"account": id}); res.Code != 200 {
					t.Fatal(res.Code)
				}
			}
			if calls == 2 {
				return fakeGoogle(`{"historyId":"11","history":[{"id":"11","messagesAdded":[{"message":{"id":"ac"}}]}]}`), nil
			}
			if path.Base(r.URL.Path) == "ac" {
				return fakeGoogle(`{"id":"ac","labelIds":["IMPORTANT","INBOX","UNREAD"]}`), nil
			}
			return fakeGoogle(`{"historyId":"10"}`), nil
		})
		input := map[string]string{"account": id, "cursor": "10", "action": "watch"}
		start := time.Now()
		res := connectorCall(h, token, "alerts", input)
		if res.Code != 200 || !strings.Contains(res.Body.String(), `"ac"`) || time.Since(start) != 15*time.Second {
			t.Fatal(res.Code, res.Body, time.Since(start))
		}
		if result := connectorCall(h, token, "alerts", input).Code; result != 404 || calls != 4 {
			t.Fatal(result, calls)
		}
	})
}
