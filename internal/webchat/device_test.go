package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// captureEvents records SSE event names and payloads for assertions.
func captureEvents(ch chan<- [2]any) func(string, any) error {
	return func(name string, value any) error {
		ch <- [2]any{name, value}
		return nil
	}
}

func decodeEvent(t *testing.T, value any) map[string]string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDeviceRoundTripDeliversOnce(t *testing.T) {
	s := testServer(t, &fakeStore{}, "")
	api := s.routes()
	owner := signIn(s, 1001)
	other := signIn(s, 1002)

	events := make(chan [2]any, 1)
	type outcome struct {
		text string
		err  error
	}
	done := make(chan outcome, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		text, err := s.deviceRoundTrip(ctx, 1001, captureEvents(events), "device_activity")
		done <- outcome{text, err}
	}()

	select {
	case ev := <-events:
		if ev[0] != "device_request" {
			t.Fatal("event", ev[0])
		}
		payload := decodeEvent(t, ev[1])
		if payload["tool"] != "device_activity" || !validID.MatchString(payload["request_id"]) {
			t.Fatal("payload", payload)
		}
		body := `{"request_id":"` + payload["request_id"] + `","result":"steps today: 4321"}`
		if w := request(api, "POST", "/v1/device/tool-result", body, ""); w.Code != 401 {
			t.Fatal("unauthenticated", w.Code)
		}
		if w := request(api, "POST", "/v1/device/tool-result", body, other); w.Code != 404 {
			t.Fatal("cross-owner accepted", w.Code)
		}
		if w := request(api, "POST", "/v1/device/tool-result", body, owner); w.Code != 200 {
			t.Fatal("owner result", w.Code, w.Body)
		}
		// A consumed request ID cannot be replayed.
		if w := request(api, "POST", "/v1/device/tool-result", body, owner); w.Code != 404 {
			t.Fatal("replay accepted", w.Code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no device_request emitted")
	}

	select {
	case out := <-done:
		if out.err != nil || out.text != "steps today: 4321" {
			t.Fatal("round trip", out.text, out.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("round trip did not finish")
	}
}

func TestDeviceRoundTripCancelAndGuards(t *testing.T) {
	s := testServer(t, &fakeStore{}, "")
	ctx, cancel := context.WithCancel(context.Background())
	events := make(chan [2]any, 1)
	go func() {
		<-events
		cancel()
	}()
	if _, err := s.deviceRoundTrip(ctx, 1001, captureEvents(events), "device_activity"); !errors.Is(err, context.Canceled) {
		t.Fatal("cancel", err)
	}
	if _, err := s.deviceRoundTrip(context.Background(), 1001, nil, "device_activity"); err == nil {
		t.Fatal("nil events accepted")
	}
	if _, err := s.deviceRoundTrip(context.Background(), 1001, func(string, any) error { return nil }, "device_shell"); err == nil {
		t.Fatal("unknown device tool accepted")
	}
}

func TestInferOffersDeviceToolsOnlyToiOS(t *testing.T) {
	var bodies []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		if len(bodies)%2 == 1 {
			fmt.Fprint(w, `{"message":{"role":"assistant","content":"","tool_calls":[{"type":"function","function":{"name":"device_activity","arguments":{}}}]},"done":true}`)
			return
		}
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"you walked 4321 steps"},"done":true}`)
	}))
	defer upstream.Close()
	s := testServer(t, &fakeStore{}, upstream.URL)
	s.tools = true
	api := s.routes()
	token := signIn(s, 1001)

	// Without the device flag or event channel the tool is not offered; the
	// model's call comes back as an unknown-tool error and it still answers.
	tr := &trace{ID: randomID(), Start: time.Now()}
	if _, err := s.infer(context.Background(), tr, 1001, nil, nil, "steps?", "", nil, nil, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(bodies[0], "device_activity") {
		t.Fatal("device tool offered without opt-in")
	}

	// A short first question must still be able to use tools when the fast
	// model is configured, as it is in production.
	s.fast = "fast"
	events := make(chan [2]any, 1)
	var requestID string
	emit := func(name string, value any) error {
		payload := decodeEvent(t, value)
		requestID = payload["request_id"]
		events <- [2]any{name, payload}
		return nil
	}
	answerCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		answer, err := s.infer(context.Background(), tr, 1001, nil, nil, "我今天走了多少步", "", nil, emit, true)
		answerCh <- answer
		errCh <- err
	}()
	select {
	case ev := <-events:
		if ev[0] != "device_request" {
			t.Fatal("event", ev[0])
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no device_request")
	}
	body := `{"request_id":"` + requestID + `","result":"steps today: 4321"}`
	if w := request(api, "POST", "/v1/device/tool-result", body, token); w.Code != 200 {
		t.Fatal("tool-result", w.Code, w.Body)
	}
	select {
	case answer := <-answerCh:
		if answer != "you walked 4321 steps" {
			t.Fatal("answer", answer)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("infer did not finish")
	}
	if err := <-errCh; err != nil {
		t.Fatal(err)
	}
	if len(tr.Calls) != 2 || tr.Calls[0].Tier != "primary" || len(bodies) != 4 || !strings.Contains(bodies[2], "device_activity") {
		t.Fatal("short iOS question bypassed the device tools")
	}
	raw, _ := json.Marshal(tr)
	if !strings.Contains(string(raw), "device.roundtrip") || strings.Contains(string(raw), "steps today: 4321") {
		t.Fatal("expected only device round trip metadata in trace")
	}
	// The opted-in request offered the tool; the tool result reached round two.
	last := bodies[len(bodies)-1]
	if !strings.Contains(last, "steps today: 4321") {
		t.Fatal("tool result missing", last)
	}
}

func TestShortDeviceRouting(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string
			Tools []json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if len(body.Tools) != 0 {
			w.WriteHeader(http.StatusBadRequest) // old relay
			return
		}
		fmt.Fprintf(w, `{"message":{"role":"assistant","content":%q},"done":true}`, body.Model)
	}))
	defer upstream.Close()
	s := testServer(t, &fakeStore{}, upstream.URL)
	s.fast, s.tools = "fast", true
	s.googleApps = newGooglePlugin(Config{}, unitGrants{})
	events := func(string, any) error { return nil }
	for _, tc := range []struct {
		q              string
		ios, needsTool bool
	}{
		{"我今天走了多少步", true, true},
		{"How many steps today?", true, true},
		{"今天消耗了多少千卡", true, true},
		{"今天有日程吗", true, true},
		{"查看提醒事项", true, true},
		{"有哪些高优先级的未读邮件", true, true},
		{"Classify my Gmail", true, true},
		{"有哪些高优先级的未读邮件", false, false},
		{"你好", true, false},
		{"我今天走了多少步", false, false},
	} {
		tr := &trace{ID: randomID(), Start: time.Now()}
		answer, err := s.infer(t.Context(), tr, 1001, nil, nil, tc.q, "", nil, events, tc.ios)
		if len(tr.Calls) != 1 {
			t.Fatalf("%q unexpected retry: %+v", tc.q, tr.Calls)
		}
		if tc.needsTool {
			if !errors.Is(err, errModel) || answer != "" || tr.Calls[0].Tier != "primary" {
				t.Fatalf("%q fell back to a tool-less answer", tc.q)
			}
		} else if err != nil || answer != "fast" {
			t.Fatalf("%q lost fast routing: %s %v", tc.q, answer, err)
		}
	}
}
