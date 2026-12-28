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
	"regexp"
	"strings"
	"time"

	"personal-agent/internal/chat"
)

const (
	address      = "127.0.0.1:11439"
	upstream     = "http://127.0.0.1:11434/api/chat"
	systemPrompt = chat.WebchatPlainPrompt
	maxTools     = 32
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

type toolCallFunction struct {
	Index     int             `json:"index"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type toolCall struct {
	Type     string           `json:"type"`
	Function toolCallFunction `json:"function"`
}

type toolSpec struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

type message struct {
	Role      string     `json:"role"`
	Content   string     `json:"content"`
	ToolCalls []toolCall `json:"tool_calls,omitempty"`
	ToolName  string     `json:"tool_name,omitempty"`
}

type input struct {
	Model    string     `json:"model"`
	Messages []message  `json:"messages"`
	Stream   bool       `json:"stream"`
	Think    bool       `json:"think"`
	Tools    []toolSpec `json:"tools,omitempty"`
	Options  struct {
		NumPredict int `json:"num_predict"`
	} `json:"options"`
}

// Require each exact field once, including false values. Go's ordinary struct
// decoder also accepts duplicate keys, different casing and null booleans.
func object(raw []byte, fields map[string]any) bool {
	return scanObject(raw, fields, nil)
}

// objectOpt additionally permits the named optional fields to be absent; a
// present optional field is still decoded strictly and may not be null.
func objectOpt(raw []byte, fields, optional map[string]any) bool {
	return scanObject(raw, fields, optional)
}

func scanObject(raw []byte, fields, optional map[string]any) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	for d.More() {
		token, err := d.Token()
		name, ok := token.(string)
		if err != nil || !ok {
			return false
		}
		target, found := fields[name]
		if !found && optional != nil {
			target, found = optional[name]
		}
		if !found {
			return false
		}
		var value json.RawMessage
		if d.Decode(&value) != nil || bytes.Equal(value, []byte("null")) || json.Unmarshal(value, target) != nil {
			return false
		}
		delete(fields, name)
		if optional != nil {
			delete(optional, name)
		}
	}
	token, err := d.Token()
	return err == nil && token == json.Delim('}') && len(fields) == 0 && d.Decode(new(any)) == io.EOF
}

var toolNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

func isJSONObjectRaw(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && raw[0] == '{' && json.Valid(raw)
}

// Bound schemas for the combined memory, delegation, Google and iOS tools.
func validToolSpecs(raws []json.RawMessage, out *[]toolSpec) bool {
	if len(raws) == 0 || len(raws) > maxTools {
		return false
	}
	seen := map[string]bool{}
	for _, raw := range raws {
		var typ string
		var fnRaw json.RawMessage
		if !object(raw, map[string]any{"type": &typ, "function": &fnRaw}) || typ != "function" {
			return false
		}
		var s toolSpec
		var params json.RawMessage
		if !objectOpt(fnRaw, map[string]any{"name": &s.Function.Name, "description": &s.Function.Description, "parameters": &params}, nil) ||
			!toolNamePattern.MatchString(s.Function.Name) || seen[s.Function.Name] ||
			s.Function.Description == "" || len(s.Function.Description) > 1024 ||
			len(params) > 8192 || !isJSONObjectRaw(params) {
			return false
		}
		seen[s.Function.Name] = true
		s.Type = "function"
		s.Function.Parameters = params
		*out = append(*out, s)
	}
	return true
}

// parseToolCalls validates 1-4 function calls and returns them for forwarding.
func parseToolCalls(raws []json.RawMessage) ([]toolCall, bool) {
	if len(raws) == 0 {
		return nil, true
	}
	if len(raws) > 4 {
		return nil, false
	}
	calls := make([]toolCall, 0, len(raws))
	for _, raw := range raws {
		var c toolCall
		var fnRaw json.RawMessage
		if !object(raw, map[string]any{"type": &c.Type, "function": &fnRaw}) || c.Type != "function" {
			return nil, false
		}
		var index *int
		if !objectOpt(fnRaw, map[string]any{"name": &c.Function.Name, "arguments": &c.Function.Arguments}, map[string]any{"index": &index}) ||
			!toolNamePattern.MatchString(c.Function.Name) || index != nil && *index < 0 ||
			len(c.Function.Arguments) > 4096 || !isJSONObjectRaw(c.Function.Arguments) {
			return nil, false
		}
		calls = append(calls, c)
	}
	return calls, true
}

// toolMessage validates one message of a tool-loop conversation and reports
// its size contribution. The first system message is validated separately.
func toolMessage(raw json.RawMessage, m *message, size *int) bool {
	var callsRaw []json.RawMessage
	var toolName string
	fields := map[string]any{"role": &m.Role, "content": &m.Content}
	optional := map[string]any{"tool_calls": &callsRaw, "tool_name": &toolName}
	if !objectOpt(raw, fields, optional) {
		return false
	}
	calls, ok := parseToolCalls(callsRaw)
	if !ok {
		return false
	}
	m.ToolCalls = calls
	m.ToolName = toolName
	*size += len(m.Content) + len(toolName)
	for _, c := range calls {
		*size += len(c.Function.Name) + len(c.Function.Arguments)
	}

	switch m.Role {
	case "user":
		return len(calls) == 0 && toolName == "" && strings.TrimSpace(m.Content) != "" && len(m.Content) <= 8192
	case "assistant":
		if toolName != "" || len(m.Content) > 32768 {
			return false
		}
		if len(calls) == 0 {
			return strings.TrimSpace(m.Content) != ""
		}
		return true
	case "tool":
		return len(calls) == 0 && toolNamePattern.MatchString(toolName) && len(m.Content) <= 16384
	}
	return false
}

func (in *input) valid(raw []byte, model string, fast ...string) bool {
	var options json.RawMessage
	var messages []json.RawMessage
	var toolsRaw []json.RawMessage
	optional := map[string]any{"tools": &toolsRaw}
	if !objectOpt(raw, map[string]any{"model": &in.Model, "messages": &messages, "stream": &in.Stream, "think": &in.Think, "options": &options}, optional) ||
		(in.Model != model && (len(fast) != 1 || fast[0] == "" || in.Model != fast[0])) || in.Think || !object(options, map[string]any{"num_predict": &in.Options.NumPredict}) || in.Options.NumPredict != 2048 {
		return false
	}
	// scanObject deletes optional entries it consumes.
	_, toolsPending := optional["tools"]
	offered := !toolsPending
	if offered && !validToolSpecs(toolsRaw, &in.Tools) {
		return false
	}
	if len(messages) < 2 || len(messages) > 65 {
		return false
	}
	var system message
	if !object(messages[0], map[string]any{"role": &system.Role, "content": &system.Content}) || system.Role != "system" {
		return false
	}
	agentPrompt := chat.IsWebchatAgentPrompt(system.Content)
	toolMode := offered || agentPrompt
	switch {
	case agentPrompt:
		if in.Stream {
			return false
		}
	case offered:
		if system.Content != systemPrompt && system.Content != chat.ToolSystemPrompt {
			return false
		}
	default:
		if system.Content != systemPrompt {
			return false
		}
	}
	in.Messages = append(in.Messages, system)
	start := 1
	var memory message
	if object(messages[start], map[string]any{"role": &memory.Role, "content": &memory.Content}) && memory.Role == "system" {
		if !chat.IsWebchatMemoryContext(memory.Content) {
			return false
		}
		in.Messages = append(in.Messages, memory)
		start++
	}
	n := len(messages) - start
	if n < 1 || !toolMode && (n > 41 || n%2 == 0) {
		return false
	}
	history := 0
	exchange := false
	pendingTool := ""
	for i, rawMessage := range messages[start:] {
		var m message
		if toolMode {
			if !toolMessage(rawMessage, &m, &history) || i == 0 && m.Role != "user" {
				return false
			}
			// The API serializes each call and its result as an adjacent pair.
			if pendingTool != "" {
				if m.Role != "tool" || m.ToolName != pendingTool {
					return false
				}
				pendingTool = ""
				exchange = true
			} else if m.Role == "tool" {
				return false
			} else if len(m.ToolCalls) != 0 {
				if len(m.ToolCalls) != 1 {
					return false
				}
				pendingTool = m.ToolCalls[0].Function.Name
			}
		} else {
			if !object(rawMessage, map[string]any{"role": &m.Role, "content": &m.Content}) || strings.TrimSpace(m.Content) == "" {
				return false
			}
			if i%2 == 0 && (m.Role != "user" || len(m.Content) > 8192) || i%2 != 0 && m.Role != "assistant" {
				return false
			}
			if i < n-1 {
				history += len(m.Content)
			}
		}
		in.Messages = append(in.Messages, m)
	}
	if pendingTool != "" || toolMode && !offered && !exchange {
		return false
	}
	budget := 32 << 10
	if toolMode {
		budget = 192 << 10
	}
	return history <= budget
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
	// Worst case for a JSON-escaped 32 KiB history and 8 KiB question, plus
	// bounded tool schemas and exchanges.
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 384<<10))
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
			Prompt     int             `json:"prompt_eval_count,omitempty"`
			Completion int             `json:"eval_count,omitempty"`
			Message    json.RawMessage `json:"message"`
			Done       bool            `json:"done"`
			Error      string          `json:"error,omitempty"`
		}
		err := dec.Decode(&chunk)
		var m message
		if err == nil {
			// Upstream may attach fields we do not model (thinking, malformed
			// tool_calls). Decode strictly first; on failure keep only the
			// role and content so nothing unvalidated is forwarded.
			if json.Unmarshal(chunk.Message, &m) != nil {
				var plain struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				}
				if json.Unmarshal(chunk.Message, &plain) != nil {
					err = io.ErrUnexpectedEOF
				} else {
					m = message{Role: plain.Role, Content: plain.Content}
				}
			}
		}
		// Native Ollama emits function calls without a type. Normalize those
		// on the provider side only; incoming Webchat requests stay strict.
		for i := range m.ToolCalls {
			call := &m.ToolCalls[i]
			if call.Type == "" && toolNamePattern.MatchString(call.Function.Name) && isJSONObjectRaw(call.Function.Arguments) {
				call.Type = "function"
			}
		}
		total += len(m.Content)
		out := struct {
			Prompt     int     `json:"prompt_eval_count,omitempty"`
			Completion int     `json:"eval_count,omitempty"`
			Message    message `json:"message"`
			Done       bool    `json:"done"`
			Error      string  `json:"error,omitempty"`
		}{Prompt: chunk.Prompt, Completion: chunk.Completion, Message: m, Done: chunk.Done, Error: chunk.Error}
		if err != nil || chunk.Error != "" || m.Role != "assistant" || total > 32<<10 || (!stream && !chunk.Done) {
			if !sent {
				w.WriteHeader(http.StatusBadGateway)
			}
			return
		}
		if !out.Done || out.Prompt <= 0 || out.Completion <= 0 || out.Prompt > 10000000 || out.Completion > 10000000 {
			out.Prompt = 0
			out.Completion = 0
		}
		if enc.Encode(out) != nil {
			return
		}
		sent = true
		if !stream || out.Done {
			return
		}
		if http.NewResponseController(w).Flush() != nil {
			return
		}
	}
}
