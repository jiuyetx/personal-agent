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
		"too-large":         strings.Repeat(" ", 256<<10) + body,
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
