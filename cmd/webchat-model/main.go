// Command webchat-model is the loopback-only end of a dedicated SSH reverse
// forward. It deliberately exposes no generic Ollama or personal-agent routes.
package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	address      = "127.0.0.1:11439"
	upstream     = "http://127.0.0.1:11434/api/chat"
	systemPrompt = "You are a chat assistant. You have no tools or access to files, notes, accounts or other conversations."
)

func main() {
	model := os.Getenv("WEBCHAT_MODEL")
	if strings.TrimSpace(model) == "" {
		log.Fatal("WEBCHAT_MODEL required")
	}
	srv := http.Server{
		Addr: address, Handler: newRelay(model),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 100 * time.Second,
		IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10, ErrorLog: log.New(io.Discard, "", 0),
	}
	if srv.ListenAndServe() != nil {
		log.Fatal("webchat-model stopped")
	}
}

type relay struct {
	fast   string
	model  string
	client *http.Client
	slots  chan struct{}
}

func newRelay(model string) *relay {
	return &relay{
		model: model, fast: strings.TrimSpace(os.Getenv("WEBCHAT_FAST_MODEL")), slots: make(chan struct{}, 2),
		client: &http.Client{
			Timeout:       88 * time.Second,
			Transport:     &http.Transport{DisableCompression: true, IdleConnTimeout: time.Minute},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type input struct {
	Model    string    `json:"model"`
	Messages []message `json:"messages"`
	Stream   bool      `json:"stream"`
	Think    bool      `json:"think"`
	Options  struct {
		NumPredict int `json:"num_predict"`
	} `json:"options"`
}

// Require each exact field once, including false values. Go's ordinary struct
// decoder also accepts duplicate keys, different casing and null booleans.
func object(raw []byte, fields map[string]any) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	for d.More() {
		token, err := d.Token()
		name, ok := token.(string)
		if err != nil || !ok || fields[name] == nil {
			return false
		}
		var value json.RawMessage
		if d.Decode(&value) != nil || bytes.Equal(value, []byte("null")) || json.Unmarshal(value, fields[name]) != nil {
			return false
		}
		delete(fields, name)
	}
	token, err := d.Token()
	return err == nil && token == json.Delim('}') && len(fields) == 0 && d.Decode(new(any)) == io.EOF
}

func (in *input) valid(raw []byte, model string, fast ...string) bool {
	var options json.RawMessage
	var messages []json.RawMessage
	if !object(raw, map[string]any{"model": &in.Model, "messages": &messages, "stream": &in.Stream, "think": &in.Think, "options": &options}) ||
		(in.Model != model && (len(fast) != 1 || fast[0] == "" || in.Model != fast[0])) || in.Think || !object(options, map[string]any{"num_predict": &in.Options.NumPredict}) || in.Options.NumPredict != 2048 {
		return false
	}
	// Exactly one system instruction, up to 20 complete turns, one question.
	n := len(messages)
	if n < 2 || n > 42 || n%2 != 0 {
		return false
	}
	history := 0
	for i, rawMessage := range messages {
		var m message
		if !object(rawMessage, map[string]any{"role": &m.Role, "content": &m.Content}) || strings.TrimSpace(m.Content) == "" {
			return false
		}
		switch {
		case i == 0:
			if m.Role != "system" || m.Content != systemPrompt {
				return false
			}
		case i%2 == 1:
			if m.Role != "user" || len(m.Content) > 8192 {
				return false
			}
		default:
			if m.Role != "assistant" {
				return false
			}
		}
		if i > 0 && i < n-1 {
			history += len(m.Content)
		}
		in.Messages = append(in.Messages, m)
	}
	return history <= 32<<10
}

func (p *relay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost || r.URL.Path != "/api/chat" || r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || r.Header.Get("Origin") != "" || r.Header.Get("Content-Encoding") != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	default:
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	// Worst case for a JSON-escaped 32 KiB history and 8 KiB question.
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
	var in input
	if err != nil || !in.valid(raw, p.model, p.fast) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	// Rebuild both headers and payload. No raw request, credential or browser
	// data except validated messages is ever forwarded.
	body, err := json.Marshal(in)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, upstream, bytes.NewReader(body))
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusNotFound {
		// Preserve only the status signal needed for admission and routing.
		w.WriteHeader(resp.StatusCode)
		return
	}
	if resp.StatusCode != http.StatusOK {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	forward(w, resp.Body, in.Stream)
}

// Re-encode only what webchat consumes. Never forward upstream errors, thought
// fields, tools or headers. A mid-stream failure leaves no completion marker.
func forward(w http.ResponseWriter, body io.Reader, stream bool) {
	limit := int64(128 << 10)
	if stream {
		w.Header().Set("Content-Type", "application/x-ndjson")
		limit = 2 << 20
	} else {
		w.Header().Set("Content-Type", "application/json")
	}
	dec := json.NewDecoder(io.LimitReader(body, limit))
	enc := json.NewEncoder(w)
	sent, total := false, 0
	for {
		var chunk struct {
			Prompt     int     `json:"prompt_eval_count,omitempty"`
			Completion int     `json:"eval_count,omitempty"`
			Message    message `json:"message"`
			Done       bool    `json:"done"`
			Error      string  `json:"error,omitempty"`
		}
		err := dec.Decode(&chunk)
		total += len(chunk.Message.Content)
		if err != nil || chunk.Error != "" || chunk.Message.Role != "assistant" || total > 32<<10 || (!stream && !chunk.Done) {
			if !sent {
				w.WriteHeader(http.StatusBadGateway)
			}
			return
		}
		if !chunk.Done || chunk.Prompt <= 0 || chunk.Completion <= 0 || chunk.Prompt > 10000000 || chunk.Completion > 10000000 {
			chunk.Prompt = 0
			chunk.Completion = 0
		}
		if enc.Encode(chunk) != nil {
			return
		}
		sent = true
		if !stream || chunk.Done {
			return
		}
		if http.NewResponseController(w).Flush() != nil {
			return
		}
	}
}
