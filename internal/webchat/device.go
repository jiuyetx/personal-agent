package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"personal-agent/internal/chat"
)

// Device tools run on the iOS client, not on the server: the model asks for
// one, the stream carries a device_request event, the app executes it against
// HealthKit/EventKit and posts the text back to /v1/device/tool-result. The
// pending call is bound to the chat owner and consumed once.
const (
	deviceWait        = 30 * time.Second
	deviceMaxPending  = 4
	deviceResultLimit = 16 << 10
)

type deviceCall struct {
	owner int64
	ch    chan string
}

var deviceToolNames = map[string]bool{
	"device_activity":  true,
	"device_events":    true,
	"device_reminders": true,
}

// deviceRoundTrip emits one device_request event and blocks until the client
// posts the result, the wait budget expires, or the chat request ends.
func (s *server) deviceRoundTrip(ctx context.Context, owner int64, events func(string, any) error, tool string) (string, error) {
	if events == nil || !deviceToolNames[tool] {
		return "", errors.New("device channel unavailable")
	}
	id := randomID()
	call := deviceCall{owner: owner, ch: make(chan string, 1)}
	s.mu.Lock()
	if s.deviceCalls == nil {
		s.deviceCalls = make(map[string]deviceCall)
	}
	if len(s.deviceCalls) >= deviceMaxPending {
		s.mu.Unlock()
		return "", errBusy
	}
	s.deviceCalls[id] = call
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.deviceCalls, id)
		s.mu.Unlock()
	}()
	if err := events("device_request", map[string]string{"request_id": id, "tool": tool}); err != nil {
		return "", err
	}
	timer := time.NewTimer(deviceWait)
	defer timer.Stop()
	select {
	case result := <-call.ch:
		return result, nil
	case <-timer.C:
		return "", errors.New("device did not respond in time")
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// deviceTools returns the client-executed tools offered only to streaming
// iOS chat requests (the X-Webchat-Device header opts in).
func (s *server) deviceTools(owner int64, events func(string, any) error) []chat.Tool {
	specs := []struct{ name, description string }{
		{"device_activity", "Read the user's iPhone HealthKit summary for today: steps, walking/running distance, active energy and exercise time. Only available while the user chats from the iPhone app."},
		{"device_events", "List the user's iPhone system calendar events for the next seven days. Only available while the user chats from the iPhone app."},
		{"device_reminders", "List the user's incomplete iPhone reminders. Only available while the user chats from the iPhone app."},
	}
	tools := make([]chat.Tool, 0, len(specs))
	for _, spec := range specs {
		name := spec.name
		tools = append(tools, chat.Tool{
			Name:        name,
			Description: spec.description,
			ReadOnly:    true,
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args struct{}
				if decodeStrict(raw, &args) != nil {
					return "", errInvalid
				}
				return s.deviceRoundTrip(ctx, owner, events, name)
			},
		})
	}
	return tools
}

type deviceResultBody struct {
	RequestID string `json:"request_id"`
	Result    string `json:"result"`
}

// deviceResult receives the text a device tool produced on the client. The
// pending call must belong to the same owner and is removed before delivery,
// so a result can never be replayed or cross accounts.
func (s *server) deviceResult(w http.ResponseWriter, r *http.Request) {
	owner, err := s.authorize(r)
	if err != nil {
		reply(w, status(err), nil)
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		reply(w, 400, nil)
		return
	}
	var body deviceResultBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 40<<10))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF ||
		!validID.MatchString(body.RequestID) || len(body.Result) > deviceResultLimit {
		reply(w, 400, nil)
		return
	}
	s.mu.Lock()
	call, ok := s.deviceCalls[body.RequestID]
	if ok && call.owner == owner {
		delete(s.deviceCalls, body.RequestID)
	} else {
		ok = false
	}
	s.mu.Unlock()
	if !ok {
		reply(w, 404, nil)
		return
	}
	select {
	case call.ch <- body.Result:
	default:
	}
	reply(w, 200, map[string]bool{"ok": true})
}
