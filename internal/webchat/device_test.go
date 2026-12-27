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

	// With opt-in the round trip runs end to end through the real endpoint.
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
		answer, err := s.infer(context.Background(), tr, 1001, nil, nil, "steps today?", "", nil, emit, true)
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
	// The opted-in request offered the tool; the tool result reached round two.
	last := bodies[len(bodies)-1]
	if !strings.Contains(last, "steps today: 4321") {
		t.Fatal("tool result missing", last)
	}
}
