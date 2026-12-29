package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"

	"personal-agent/internal/modeltrace"
)

func TestRelayDiagnostics(t *testing.T) {
	const chunk = `{"message":{"role":"assistant","content":"ok"},"done":false}` + "\n"
	for _, tc := range []struct {
		name, req, upstreamBody, relayCode, ollamaCode string
		upstreamStatus, responseStatus                 int
		dialErr                                        error
	}{
		{"success", sample(true), chunk + strings.Replace(chunk, "false", "true", 1), "ok", "ok", 200, 200, nil},
		{"model rejected", strings.Replace(sample(true), sampleModel, "private", 1), "", "model_denied", "", 0, 400, nil},
		{"prompt rejected", strings.Replace(sample(true), systemPrompt, "private", 1), "", "system_prompt", "", 0, 400, nil},
		{"unreachable Ollama", sample(false), "", "ok", "connection_refused", 0, 502, syscall.ECONNREFUSED},
		{"missing model", sample(false), "private", "ok", "not_found", 404, 404, nil},
		{"server error", sample(false), "private", "ok", "http_error", 500, 502, nil},
		{"memory limit", sample(false), `{"error":"model requires more system memory (private)"}`, "ok", "memory_limit", 500, 502, nil},
		{"model without tools", sample(false), `{"error":"private does not support tools"}`, "ok", "tools_unsupported", 400, 502, nil},
		{"invalid response", sample(false), "private", "ok", "invalid_response", 200, 502, nil},
		{"runner stopped mid-stream", sample(true), chunk + `{"error":"model runner has unexpectedly stopped: private"}`, "ok", "runner_stopped", 200, 200, nil},
		{"stream error", sample(true), chunk + `{"error":"private"}`, "ok", "inference_error", 200, 200, nil},
		{"missing terminal frame", sample(true), chunk, "ok", "incomplete_stream", 200, 200, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newRelay(sampleModel)
			p.client.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
				if tc.relayCode != "ok" {
					t.Error("rejected request reached Ollama")
				}
				if tc.dialErr != nil {
					return nil, tc.dialErr
				}
				headers := make(http.Header)
				headers.Set(modeltrace.RelayHeader, "private")
				headers.Set(modeltrace.OllamaTrailer, "private")
				return &http.Response{StatusCode: tc.upstreamStatus, Header: headers,
					Body: io.NopCloser(strings.NewReader(tc.upstreamBody))}, nil
			})
			api := httptest.NewServer(p)
			defer api.Close()
			resp, err := api.Client().Post(api.URL+"/api/chat", "application/json", strings.NewReader(tc.req))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != tc.responseStatus || strings.Contains(string(body), "private") ||
				strings.Contains(fmt.Sprint(resp.Header, resp.Trailer), "private") {
				t.Fatalf("unexpected relay response: HTTP %d, %v", resp.StatusCode, err)
			}
			relay, present := modeltrace.Decode(resp.Header.Get(modeltrace.RelayHeader), modeltrace.RelayHeader)
			if !present || relay.Code != tc.relayCode {
				t.Fatalf("relay result: %+v", relay)
			}
			result, present := modeltrace.Decode(resp.Trailer.Get(modeltrace.OllamaTrailer), modeltrace.OllamaTrailer)
			if present != (tc.ollamaCode != "") || result.Code != tc.ollamaCode || result.Status != tc.upstreamStatus {
				t.Fatalf("Ollama result: %+v, present=%t", result, present)
			}
		})
	}
}
