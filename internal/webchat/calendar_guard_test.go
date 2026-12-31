package webchat

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/chat"
)

func TestCalendarClaim(t *testing.T) {
	for _, answer := range []string{
		"09:30-10:30 与张丽线上会议", "今日安排：\n- **9：30** 需求评审",
		"日历 · 08:00 出发", "今日 10:00 的日程", "Meeting at 11:15am",
		"15:30 — CALL Alice", "Appointment 12:00", "Meet at 13:20",
	} {
		if !calendarClaim.MatchString(answer) {
			t.Errorf("missed %q", answer)
		}
	}
	for _, answer := range []string{
		"天气预报更新于 09:30", "暂时无法查询日程。", "会议在 25:60",
		"calligraphy class: 09:00", "会议" + strings.Repeat("无", 50) + "11:22",
	} {
		if calendarClaim.MatchString(answer) {
			t.Errorf("unexpected claim in %q", answer)
		}
	}
	for _, question := range []string{"昨天的安排", "上周开会了吗", "之前的计划", "查历史", "Last week", "YESTERDAY", "previous meetings"} {
		if needsCalendarCheck(question, "会议 09:30", nil) {
			t.Errorf("did not skip past question %q", question)
		}
	}
}

func TestCalendarEvidence(t *testing.T) {
	results := []chat.ToolResult{
		{Call: chat.ToolCall{Name: "google_calendar"}, Output: "error: unknown tool", Failed: true},
		{Call: chat.ToolCall{Name: "google_calendar"}, Output: "No events in that range."},
		{Call: chat.ToolCall{Name: "device_events"}, Output: "Device data unavailable: denied"},
		{Call: chat.ToolCall{Name: "device_events"}, Output: "iPhone calendar: no events in the next seven days."},
		{Call: chat.ToolCall{Name: "gmail_read"}, Output: "09:30 meeting"},
	}
	if !needsCalendarCheck("今日简报", "09:30 会议", calendarEvidence(results)) {
		t.Fatal("mistook mail, empty or failed calendar calls for evidence")
	}
	results = append(results,
		chat.ToolResult{Call: chat.ToolCall{Name: "device_events"}, Output: "iPhone calendar, next seven days:\n- Dec 31, 2:00 PM Team sync (Work)\n- 12月31日 下午3:00 项目同步 (工作)"},
		chat.ToolResult{Call: chat.ToolCall{Name: "google_calendar"}, Output: "Google Calendar events:\n- 12-31 09:30 → 12-31 10:00 | 设计评审 @ Room 4"},
		chat.ToolResult{Call: chat.ToolCall{Name: "memory_search"}, Output: "some memory"},
	)
	evidence := calendarEvidence(results)
	if needsCalendarCheck("今日简报", "### 今日日历\n- **14:00** Team sync\n- 09:30–10:00 设计评审\n- 15:00 项目同步", evidence) {
		t.Fatal("did not match the calendar rows")
	}
	for _, answer := range []string{
		"09:30 会议：与张丽线上会议",
		"09:30–10:30 设计评审会议",
		"### 今日日历\n- 14:00 Team sync\n- 09:30 张丽",
	} {
		if !needsCalendarCheck("比较昨天和今天", answer, evidence) {
			t.Errorf("accepted unrelated calendar data for %q", answer)
		}
	}
}

func TestInferCalendarGuard(t *testing.T) {
	const (
		ghost    = "09:30-10:30 与张丽线上会议"
		repeated = "今日安排：09：30 再次开会"
		verified = "14:00 Team sync 会议"
		noData   = "未查询到日历数据"
	)
	say := func(text string) message { return message{Role: "assistant", Content: text} }
	call := func(name, args string) message {
		return message{Role: "assistant", ToolCalls: []toolCall{{Type: "function", Function: toolCallFunction{Name: name, Arguments: json.RawMessage(args)}}}}
	}
	calendar := call("google_calendar", "{}")
	memory := call("memory_search", `{"query":"private-query"}`)
	save := call("memory_add", `{"content":"喜欢绿茶"}`)
	for _, tc := range []struct {
		name, question            string
		rounds                    []message
		want                      string
		retryAt                   int // one-based model call, zero when no retry is expected
		background, plain, device bool
	}{
		{name: "retry removes claim", rounds: []message{say(ghost), say(noData)}, retryAt: 2, want: noData},
		{name: "still unverified", rounds: []message{say(ghost), say(repeated)}, retryAt: 2, want: calendarUnverified},
		{name: "invented lookup without a time", question: "确认会议来源", rounds: []message{say("经查询 iPhone 日历，会议来自共享日历。"), say(noData)}, retryAt: 2, want: noData},
		{name: "lookup attributed to wrong source", rounds: []message{calendar, say("经查询 iPhone 日历，" + verified), say("经查询 Google 日历，" + verified)}, retryAt: 3, want: "经查询 Google 日历，" + verified},
		{name: "background", background: true, rounds: []message{memory, say(ghost), say(ghost)}, retryAt: 3, want: calendarUnverified},
		{name: "past question", question: "昨天的简报", rounds: []message{say(ghost)}, want: ghost},
		{name: "calendar in earlier round", rounds: []message{calendar, memory, say(verified)}, want: verified},
		{name: "unrelated calendar event still retries", rounds: []message{calendar, say(ghost), say(ghost)}, retryAt: 3, want: calendarUnverified},
		{name: "device verifies", device: true, rounds: []message{call("device_events", "{}"), say(verified)}, want: verified},
		{name: "retry verifies", rounds: []message{say(ghost), calendar, say(verified)}, retryAt: 2, want: verified},
		{name: "retry cannot repeat write", question: "请记住我喜欢绿茶，给我今日简报", rounds: []message{save, say(ghost), save, say(noData)}, retryAt: 3, want: noData},
		{name: "retry fails after lookup", rounds: []message{say(ghost), calendar, {}}, retryAt: 2, want: calendarUnverified},
		{name: "rejected device call", rounds: []message{call("device_events", "{}"), say(ghost), say(noData)}, retryAt: 3, want: noData},
		{name: "failed calendar call", rounds: []message{call("google_calendar", `{"start":"invalid"}`), say(ghost), say(noData)}, retryAt: 3, want: noData},
		{name: "plain calendar stream", plain: true, rounds: []message{say(ghost)}, want: calendarUnverified},
		{name: "plain other stream", question: "你好", plain: true, rounds: []message{say(ghost)}, want: ghost + calendarDisclaimer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := googleFixture(t, 1001, "calendar")
			fakeGoogleAPI(t, s)
			s.tools = !tc.plain
			s.model.endpoint = "https://model.example"
			question := tc.question
			if question == "" {
				question = "今日简报"
			}
			round := 0
			s.model.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
				round++
				var in struct {
					Messages []message
					Tools    []ollamaTool
				}
				if json.NewDecoder(r.Body).Decode(&in) != nil || round > len(tc.rounds) {
					t.Fatalf("unexpected model request %d", round)
				}
				if !tc.plain && !chat.IsWebchatAgentPrompt(in.Messages[0].Content) {
					t.Fatal("invalid relay prompt")
				}
				wantQuestion := question
				if tc.retryAt > 0 && round >= tc.retryAt {
					wantQuestion = calendarRetryInstruction + question
					for _, tool := range in.Tools {
						if tool.Function.Name == "memory_add" || tool.Function.Name == "gmail_send" || tool.Function.Name == "calendar_event" {
							t.Fatal("offered write on retry")
						}
					}
					if tc.background && (len(in.Messages) < 4 || in.Messages[3].ToolName != "memory_search") {
						t.Fatal("retry lost earlier tool exchange")
					}
				}
				if in.Messages[1].Content != wantQuestion {
					t.Fatalf("round %d question %q, want %q", round, in.Messages[1].Content, wantQuestion)
				}
				reply := tc.rounds[round-1]
				raw, _ := json.Marshal(modelChunk{Message: reply, Done: true})
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
			})
			ctx := t.Context()
			if tc.background {
				ctx = context.WithValue(ctx, scheduledExecutionKey{}, scheduledExecution{taskID: randomID()})
			}
			tr := &trace{ID: randomID(), Start: time.Now()}
			var streamed string
			emit := func(delta string) error { streamed += delta; return nil }
			if tc.background {
				emit = nil
			}
			var events func(string, any) error
			if tc.device {
				api, token := s.routes(), signIn(s, 1001)
				events = func(name string, value any) error {
					event := decodeEvent(t, value)
					if name != "device_request" || event["tool"] != "device_events" {
						t.Fatalf("unexpected event %q, %v", name, event)
					}
					body := `{"request_id":"` + event["request_id"] + `","result":"iPhone calendar, next seven days:\n- 14:00 Team sync"}`
					if w := request(api, "POST", "/v1/device/tool-result", body, token); w.Code != 200 {
						t.Fatalf("device result status %d", w.Code)
					}
					return nil
				}
			}
			got, err := s.infer(ctx, tr, 1001, nil, nil, question, "", emit, events, tc.device)
			if err != nil || got != tc.want || round != len(tc.rounds) || emit != nil && streamed != got {
				t.Fatalf("rounds=%d, answer=%q, streamed=%q, err=%v", round, got, streamed, err)
			}
			raw, _ := json.Marshal(tr)
			log := string(raw)
			if strings.Contains(log, "private-query") || strings.Contains(log, "Team sync") || strings.Contains(log, ghost) {
				t.Fatalf("private data in trace %s", raw)
			}
			if strings.Contains(log, "tools.calendar_retry") != (tc.retryAt > 0) || strings.Contains(log, "tool.device_events") != tc.device {
				t.Fatalf("unexpected retries or rejected tool traced as executed: %s", raw)
			}
			if got == verified && !tc.device && strings.Count(log, "tool.google_calendar") != 1 {
				t.Fatalf("expected one calendar span: %s", raw)
			}
			if memoryChangeRequested(question) && len(s.store.(*fakeStore).mems) != 1 {
				t.Fatal("expected exactly one memory write")
			}
		})
	}
}
