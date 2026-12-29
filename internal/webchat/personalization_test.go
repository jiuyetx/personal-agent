package webchat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/chat"
)

func checkPersonalization(t *testing.T, db *store) {
	const owner int64 = 8851
	s := testServer(t, db, "")
	h := s.routes()
	token, other := signIn(s, owner), signIn(s, owner+1)
	conv := randomID()
	if err := db.appendTurn(t.Context(), owner, conv, turn{Revision: 1, Question: "上次进展", Answer: "等审批"}); err != nil {
		t.Fatal(err)
	}
	add := request(h, "POST", "/v1/memories", fmt.Sprintf(`{"kind":"episode","content":"等审批","conversation_id":%q}`, conv), token)
	var entry memoryEntry
	if add.Code != 200 || json.Unmarshal(add.Body.Bytes(), &entry) != nil || entry.Kind != "episode" {
		t.Fatal(add.Code, add.Body)
	}
	path := "/v1/memories/" + entry.ID
	update := `{"kind":"preference","content":"每次汇报先写结论"}`
	if res := request(h, "POST", path, update, other); res.Code != 404 {
		t.Fatal("cross-account edit", res.Code, res.Body)
	}
	res := request(h, "POST", path, update, token)
	var edited memoryEntry
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &edited) != nil || edited.Conversation != conv || edited.Kind != "preference" ||
		edited.Content != "每次汇报先写结论" || edited.Updated.Before(entry.Updated) {
		t.Fatal(res.Code, res.Body)
	}
	rows, err := db.memories(t.Context(), owner)
	if err != nil || len(personalMemories(rows, "无关问题", 5)) != 1 {
		t.Fatal(rows, err)
	}
	if res := request(h, "DELETE", path, "", other); res.Code != 404 {
		t.Fatal("cross-account delete", res.Code)
	}
	if res := request(h, "DELETE", path, "", token); res.Code != 204 {
		t.Fatal(res.Code, res.Body)
	}

	// Simulate a goal which has gone a week without updates, keeping the
	// feedback timestamp inside its 14-day window for each test account.
	title := "写完报告"
	for i, id := range []int64{owner, owner, owner, owner + 1} {
		goal, err := s.createGoal(t.Context(), db, id, goalCreateBody{Title: fmt.Sprintf("%s %d", title, i+1)})
		if err != nil {
			t.Fatal(err)
		}
		row, p, err := db.goalGet(t.Context(), id, goal.ID)
		if err != nil {
			t.Fatal(err)
		}
		p.Steps = []goalStep{{ID: randomID(), Title: "写提纲", Status: "pending"}}
		sealed, err := db.goalSeal(id, goal.ID, p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.goalSave(t.Context(), id, goal.ID, row.Status, sealed, ""); err != nil {
			t.Fatal(err)
		}
	}
	future := time.Now().Add(8 * 24 * time.Hour)
	cards, err := db.feedItems(t.Context(), owner, future)
	if err != nil || len(cards) != 3 || cards[0].Reason == "" {
		t.Fatal(cards, err)
	}
	for i, card := range cards[:2] {
		j := fmt.Sprintf(`{"id":%q,"disposition":"dismissed"}`, card.ID)
		if res := request(h, "POST", "/v1/feed", j, token); res.Code != 200 {
			t.Fatal(res.Code, res.Body)
		}
		got, err := db.feedItems(t.Context(), owner, future)
		want := 2
		if i == 1 {
			want = 0
		}
		if err != nil || len(got) != want {
			t.Fatal(got, err)
		}
	}
	if got, err := db.feedItems(t.Context(), owner+1, future); err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
}

func TestConnectionCheckpointPreventsUnsafeReplay(t *testing.T) {
	ctx := t.Context()
	read := chat.Tool{ReadOnly: true, Run: func(context.Context, json.RawMessage) (string, error) {
		return "", &connectionRequired{Kind: "gmail", Mode: "read", Reason: "missing"}
	}}
	wrote := 0
	write := chat.Tool{Run: func(context.Context, json.RawMessage) (string, error) { wrote++; return "ok", nil }}
	for _, earlierWrite := range []bool{false, true} {
		cp := connectionCheckpoint{}
		if earlierWrite {
			_, _ = cp.wrap(write).Run(ctx, nil)
		}
		_, _ = cp.wrap(read).Run(ctx, nil)
		_, _ = cp.wrap(write).Run(ctx, nil) // blocked once a connection was requested
		event := cp.event()
		if event == nil || event.Kind != "gmail" || event.Resume == earlierWrite {
			t.Fatalf("event %+v", event)
		}
	}
	if wrote != 1 {
		t.Fatal("tool ran beyond checkpoint", wrote)
	}
}

func TestIOSChatEmitsVerifiedConnectionPrompt(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), `"tool_name":"gmail_search"`) {
			fmt.Fprint(w, `{"message":{"role":"assistant","content":"请连接 Gmail。"},"done":true}`)
		} else {
			if !strings.Contains(string(body), `"name":"gmail_search"`) ||
				strings.Contains(string(body), `"name":"memory_add"`) {
				t.Error("unexpected tool policy")
			}
			fmt.Fprint(w, `{"message":{"role":"assistant","content":"","tool_calls":[{"type":"function","function":{"name":"gmail_search","arguments":{}}}]},"done":true}`)
		}
	}))
	defer upstream.Close()
	s := googleFixture(t, 1001, "gmail")
	s.model.endpoint = upstream.URL
	s.tools = true
	token := signIn(s, 1002)
	r := httptest.NewRequest(http.MethodPost, testOrigin+"/v1/chat", strings.NewReader(`{"message":"整理重要邮件"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", testOrigin)
	r.Header.Set("Accept", "text/event-stream")
	r.Header.Set("X-Webchat-Device", "ios")
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "event: connection_required") ||
		!strings.Contains(body, `"resume":true`) || !strings.Contains(body, "event: done") {
		t.Fatal(w.Code, body)
	}
}
