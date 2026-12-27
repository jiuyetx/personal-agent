package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/chat"
)

const sampleModel = "qwen3.6:35b"

func sample(stream bool) string {
	return fmt.Sprintf(`{"model":"%s","messages":[{"role":"system","content":"%s"},{"role":"user","content":"Name two planets."}],"stream":%t,"think":false,"options":{"num_predict":2048}}`, sampleModel, systemPrompt, stream)
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func invoke(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer demo")
	req.Header.Set("Cookie", "cookie")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	return res
}

func TestRelayRejectsOtherRoutesAndPayloads(t *testing.T) {
	p := newRelay(sampleModel)
	p.client.Transport = roundTrip(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected upstream request"); return nil, nil })
	body := sample(true)
	for _, path := range []string{"/", "/archive", "/api/generate", "/api/chat?x=1", "/api/%63hat", "/api/chat/", "/api/embed"} {
		if invoke(p, "POST", path, body).Code != 404 {
			t.Fatal(path)
		}
	}
	if invoke(p, "GET", "/api/chat", body).Code != 404 {
		t.Fatal("accepted GET")
	}
	for name, invalid := range map[string]string{
		"empty":             "",
		"truncated":         body[:len(body)-1],
		"array":             "[" + body + "]",
		"too-large":         strings.Repeat(" ", 384<<10) + body,
		"trailing":          body + body,
		"think":             strings.Replace(body, `"think":false`, `"think":true`, 1),
		"duplicate":         strings.Replace(body, `"think":false`, `"think":true,"think":false`, 1),
		"case":              strings.Replace(body, `"think":false`, `"Think":false`, 1),
		"null":              strings.Replace(body, `"think":false`, `"think":null`, 1),
		"missing":           strings.Replace(body, `"think":false,`, "", 1),
		"other-model":       strings.Replace(body, sampleModel, "other", 1),
		"system":            strings.Replace(body, systemPrompt, "other", 1),
		"tools":             strings.Replace(body, `"think":false`, `"think":false,"tools":[]`, 1),
		"tool-role":         strings.Replace(body, `"user"`, `"tool"`, 1),
		"tool-call":         strings.Replace(body, `"user"`, `"user","tool_calls":[]`, 1),
		"options":           strings.Replace(body, "2048", `2048,"seed":1`, 1),
		"generation-budget": strings.Replace(body, "2048", "2049", 1),
		"message-budget":    strings.Replace(body, "Name two planets.", strings.Repeat("a", 8193), 1),
		"history-budget":    strings.Replace(body, `{"role":"user"`, `{"role":"user","content":"a"},{"role":"assistant","content":"`+strings.Repeat("a", 32768)+`"},{"role":"user"`, 1),
		"history-count":     strings.Replace(body, `{"role":"user"`, strings.Repeat(`{"role":"user","content":"a"},{"role":"assistant","content":"b"},`, 21)+`{"role":"user"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if w := invoke(p, "POST", "/api/chat", invalid); w.Code != 400 || w.Body.Len() != 0 {
				t.Fatal(w.Code)
			}
		})
	}
	for i := 0; i < cap(p.slots); i++ {
		p.slots <- struct{}{}
	}
	if invoke(p, "POST", "/api/chat", body).Code != 429 {
		t.Fatal("concurrency cap")
	}
}

func TestRelayForwardsOnlyChat(t *testing.T) {
	p := newRelay(sampleModel)
	p.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.String() != "http://127.0.0.1:11434/api/chat" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Content-Type") != "application/json" {
			t.Fatal("unexpected request")
		}
		var req input
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != sampleModel || len(req.Messages) != 4 || req.Messages[2].Role != "assistant" || req.Think || req.Options.NumPredict != 2048 {
			t.Fatal("unexpected request body")
		}
		content := `{"message":{"role":"assistant","content":"test","thinking":"private","tool_calls":["private"]},"model":"private","done":true}`
		if req.Stream {
			content = `{"message":{"role":"assistant","content":"one"},"done":false}` + "\n" + content
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"X-Secret": []string{"private"}}, Body: io.NopCloser(strings.NewReader(content))}, nil
	})
	for _, stream := range []bool{false, true} {
		body := strings.Replace(sample(stream), `{"role":"user"`, `{"role":"user","content":"a"},{"role":"assistant","content":"b"},{"role":"user"`, 1)
		w := invoke(p, "POST", "/api/chat", body)
		if w.Code != 200 || w.Flushed != stream || w.Header().Get("X-Secret") != "" || strings.Contains(w.Body.String(), "private") || !strings.Contains(w.Body.String(), `"done":true`) {
			t.Fatal(w.Code, w.Body)
		}
	}
}

func toolRequest(t *testing.T) string {
	t.Helper()
	return fmt.Sprintf(`{"model":"%s","messages":[{"role":"system","content":%s},{"role":"user","content":"hi"}],"stream":false,"think":false,"tools":[{"type":"function","function":{"name":"memory_search","description":"search memories","parameters":{"type":"object","properties":{"query":{"type":"string"}},"additionalProperties":false}}}],"options":{"num_predict":2048}}`,
		sampleModel, mustJSON(chat.ToolSystemPrompt))
}

func mustJSON(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

func TestRelayToolCalling(t *testing.T) {
	p := newRelay(sampleModel)
	var got input
	p.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(
			`{"message":{"role":"assistant","content":"","tool_calls":[{"type":"function","function":{"name":"memory_search","arguments":{"query":"tea"}}}]},"done":true,"prompt_eval_count":5,"eval_count":3}`))}, nil
	})
	w := invoke(p, "POST", "/api/chat", toolRequest(t))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "tool_calls") {
		t.Fatal(w.Code, w.Body)
	}
	if len(got.Tools) != 1 || got.Tools[0].Function.Name != "memory_search" || len(got.Messages) != 2 {
		t.Fatal("tools not forwarded", got.Tools, got.Messages)
	}
}

func TestRelayOllamaNativeToolCall(t *testing.T) {
	p := newRelay(sampleModel)
	p.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		// Native Ollama responses can supply an id and function without a type.
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(
			`{"message":{"role":"assistant","content":"","tool_calls":[{"id":"provider-id","function":{"index":0,"name":"device_activity","arguments":{}}}]},"done":true}`))}, nil
	})
	w := invoke(p, "POST", "/api/chat", strings.Replace(toolRequest(t), "memory_search", "device_activity", 1))
	var reply struct{ Message message }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || len(reply.Message.ToolCalls) != 1 ||
		reply.Message.ToolCalls[0].Type != "function" || reply.Message.ToolCalls[0].Function.Name != "device_activity" ||
		strings.Contains(w.Body.String(), "provider-id") {
		t.Fatal("native function was not forwarded in Webchat format", w.Body)
	}
}

func TestRelayAcceptsCombinedWebchatToolSet(t *testing.T) {
	var specs []json.RawMessage
	for _, name := range []string{
		"memory_search", "memory_add", "conversation_search",
		"google_accounts", "gmail_search", "gmail_read", "google_calendar",
		"device_activity", "device_events", "device_reminders",
	} {
		specs = append(specs, json.RawMessage(fmt.Sprintf(`{"type":"function","function":{"name":%q,"description":"test","parameters":{"type":"object"}}}`, name)))
	}
	var out []toolSpec
	if !validToolSpecs(specs, &out) || len(out) != len(specs) {
		t.Fatal("the full iOS and Google tool set was refused")
	}
	extra := json.RawMessage(`{"type":"function","function":{"name":"extra","description":"extra","parameters":{"type":"object"}}}`)
	if validToolSpecs(append(specs, extra), &out) {
		t.Fatal("accepted more than the maximum tool count")
	}
}

func TestRelayToolExchanges(t *testing.T) {
	p := newRelay(sampleModel)
	var got input
	p.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(
			`{"message":{"role":"assistant","content":"done"},"done":true,"prompt_eval_count":9,"eval_count":4}`))}, nil
	})
	body := strings.Replace(toolRequest(t), `{"role":"user","content":"hi"}]`,
		`{"role":"user","content":"hi"},{"role":"assistant","content":"","tool_calls":[{"type":"function","function":{"name":"memory_search","arguments":{"query":"tea"}}}]},{"role":"tool","tool_name":"memory_search","content":"a memory"}]`, 1)
	w := invoke(p, "POST", "/api/chat", body)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if len(got.Messages) != 4 || got.Messages[2].ToolCalls[0].Function.Name != "memory_search" || got.Messages[3].ToolName != "memory_search" {
		t.Fatal("exchange not forwarded", got.Messages)
	}
}

func TestRelayRejectsBadToolPayloads(t *testing.T) {
	p := newRelay(sampleModel)
	p.client.Transport = roundTrip(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected upstream request"); return nil, nil })
	toolsField := `,"tools":[{"type":"function","function":{"name":"memory_search","description":"search memories","parameters":{"type":"object","properties":{"query":{"type":"string"}},"additionalProperties":false}}}]`
	withTools := func(messages, tools string) string {
		return fmt.Sprintf(`{"model":"%s","messages":[%s],"stream":false,"think":false%s,"options":{"num_predict":2048}}`, sampleModel, messages, tools)
	}
	sys := `{"role":"system","content":` + mustJSON(chat.ToolSystemPrompt) + `}`
	user := `{"role":"user","content":"hi"}`
	for name, body := range map[string]string{
		"empty-tools":       withTools(sys+","+user, `,"tools":[]`),
		"bad-spec-name":     withTools(sys+","+user, strings.Replace(toolsField, `memory_search`, `Bad Name`, 1)),
		"dup-spec":          withTools(sys+","+user, strings.Replace(toolsField, `}]`, `},{"type":"function","function":{"name":"memory_search","description":"d","parameters":{"type":"object"}}}]`, 1)),
		"spec-array":        withTools(sys+","+user, strings.Replace(toolsField, `"parameters":{"type":"object"`, `"parameters":[1]`, 1)),
		"spec-missing":      withTools(sys+","+user, `,"tools":[{"type":"function","function":{"name":"memory_search","description":"d"}}]`),
		"tool-msg-no-tools": withTools(sys+`,`+user+`,{"role":"tool","tool_name":"memory_search","content":"x"}`, ``),
		"bad-tool-name":     withTools(sys+`,`+user+`,{"role":"tool","tool_name":"Bad Name","content":"x"}`, toolsField),
		"huge-tool-content": withTools(sys+`,`+user+`,{"role":"tool","tool_name":"memory_search","content":"`+strings.Repeat("x", 16385)+`"}`, toolsField),
	} {
		t.Run(name, func(t *testing.T) {
			if w := invoke(p, "POST", "/api/chat", body); w.Code != 400 {
				t.Fatal(w.Code, w.Body)
			}
		})
	}
	// assistant tool_calls and tool results without a tools array must fail:
	// the strict non-tool validator rejects those fields outright.
	body := withTools(sys+`,`+user+`,{"role":"assistant","content":"","tool_calls":[{"type":"function","function":{"name":"memory_search","arguments":{}}}]},{"role":"tool","tool_name":"memory_search","content":"x"}`, ``)
	if w := invoke(p, "POST", "/api/chat", body); w.Code != 400 {
		t.Fatal("tool exchange without tools", w.Code)
	}
}

func TestRelayDisconnect(t *testing.T) {
	p := newRelay(sampleModel)
	cancelled := make(chan struct{})
	p.client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		r, w := io.Pipe()
		go func() {
			defer w.Close()
			fmt.Fprintln(w, `{"message":{"role":"assistant","content":"one"},"done":false}`)
			<-req.Context().Done()
			close(cancelled)
		}()
		return &http.Response{StatusCode: 200, Body: r}, nil
	})
	api := httptest.NewServer(p)
	defer api.Close()
	client := http.Client{Timeout: 3 * time.Second}
	resp, err := client.Post(api.URL+"/api/chat", "application/json", strings.NewReader(sample(true)))
	if err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	resp.Body.Close()
	if err != nil || !strings.Contains(line, "one") {
		t.Fatal("first delta not flushed")
	}
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("upstream context not cancelled")
	}
}

func TestRelayNoUpstreamErrorDetails(t *testing.T) {
	for _, tc := range []struct {
		code int
		raw  string
		want int
	}{
		{500, "private", 502},
		{429, "private", 429},
		{404, "private", 404},
		{200, `{"error":"private"}`, 502},
		{200, `{"message":{"role":"assistant","content":"ok"},"done":false}{"error":"private"}`, 200},
	} {
		p := newRelay(sampleModel)
		p.client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: tc.code, Body: io.NopCloser(strings.NewReader(tc.raw))}, nil
		})
		w := invoke(p, "POST", "/api/chat", sample(true))
		if w.Code != tc.want || strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), `"done":true`) {
			t.Fatal(w.Code, w.Body)
		}
	}
}

func TestRelayLocalOllama(t *testing.T) {
	if os.Getenv("WEBCHAT_TEST_QWEN") != "1" {
		t.Skip("set WEBCHAT_TEST_QWEN=1 to exercise local Ollama")
	}
	p := newRelay(sampleModel)
	for _, stream := range []bool{true, false} {
		start := time.Now()
		w := invoke(p, "POST", "/api/chat", sample(stream))
		if w.Code != 200 || w.Flushed != stream || !strings.Contains(w.Body.String(), `"done":true`) {
			t.Fatal("incomplete response", w.Code)
		}
		t.Logf("stream=%t, %d frames, %s", stream, strings.Count(w.Body.String(), "\n"), time.Since(start).Round(time.Millisecond))
	}
}
