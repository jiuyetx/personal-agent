// Command webchat-model is the loopback-only end of a dedicated SSH reverse
// forward. It deliberately exposes no generic Ollama or personal-agent routes.
package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/modeltrace"
)

const (
	address            = "127.0.0.1:11439"
	upstream           = "http://127.0.0.1:11434/api/chat"
	systemPrompt       = chat.WebchatPlainPrompt
	maxTools           = 32
	defaultBodyLimit   = 384 << 10
	visionBodyLimit    = 4 << 20
	visionReadDeadline = 30 * time.Second
	visionMaxImages    = 2
	visionMaxImageSize = 1 << 20 // 1 MiB decoded per image
	visionMaxImageDim  = 4096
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
	vision string
	model  string
	client *http.Client
	slots  chan struct{}
}

func newRelay(model string) *relay {
	return &relay{
		model:  model,
		fast:   strings.TrimSpace(os.Getenv("WEBCHAT_FAST_MODEL")),
		vision: strings.TrimSpace(os.Getenv("WEBCHAT_VISION_MODEL")),
		slots:  make(chan struct{}, 2),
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
	Images    []string   `json:"images,omitempty"`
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

func validVisionImages(images []string) bool {
	if len(images) == 0 || len(images) > visionMaxImages {
		return false
	}
	maxEncoded := base64.StdEncoding.EncodedLen(visionMaxImageSize) + 16
	for _, img := range images {
		if img == "" || len(img) > maxEncoded {
			return false
		}
		raw, err := base64.StdEncoding.DecodeString(img)
		if err != nil || len(raw) == 0 || len(raw) > visionMaxImageSize {
			return false
		}
		isPNG := len(raw) >= 8 && bytes.Equal(raw[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
		isJPEG := len(raw) >= 3 && raw[0] == 0xff && raw[1] == 0xd8 && raw[2] == 0xff
		if !isPNG && !isJPEG {
			return false
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
		if err != nil || (format != "png" && format != "jpeg") ||
			cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > visionMaxImageDim || cfg.Height > visionMaxImageDim {
			return false
		}
	}
	return true
}

func (in *input) rejection(raw []byte, model string, fast ...string) string {
	return in.rejectionWithVision(raw, model, firstString(fast), "")
}

func firstString(s []string) string {
	if len(s) == 1 {
		return s[0]
	}
	return ""
}

func (in *input) rejectionWithVision(raw []byte, model, fast, vision string) string {
	var options json.RawMessage
	var messages []json.RawMessage
	var toolsRaw []json.RawMessage
	optional := map[string]any{"tools": &toolsRaw}
	if !objectOpt(raw, map[string]any{"model": &in.Model, "messages": &messages, "stream": &in.Stream, "think": &in.Think, "options": &options}, optional) {
		return "schema"
	}
	isVisionModel := vision != "" && in.Model == vision
	if in.Model != model && (fast == "" || in.Model != fast) && !isVisionModel {
		return "model_denied"
	}
	if in.Think || !object(options, map[string]any{"num_predict": &in.Options.NumPredict}) || in.Options.NumPredict != 2048 {
		return "options"
	}
	// scanObject deletes optional entries it consumes.
	_, toolsPending := optional["tools"]
	offered := !toolsPending
	if offered && !validToolSpecs(toolsRaw, &in.Tools) {
		return "tool_schema"
	}
	if len(messages) < 2 || len(messages) > 65 {
		return "messages"
	}
	var system message
	if !object(messages[0], map[string]any{"role": &system.Role, "content": &system.Content}) || system.Role != "system" {
		return "system_prompt"
	}
	agentPrompt := chat.IsWebchatAgentPrompt(system.Content)
	toolMode := offered || agentPrompt
	switch {
	case agentPrompt:
		// Both stream: false (legacy/buffered) and stream: true (live tool-path
		// streaming) are permitted under the verified agent prompt contract.
	case offered:
		if system.Content != systemPrompt && system.Content != chat.ToolSystemPrompt {
			return "system_prompt"
		}
	default:
		if system.Content != systemPrompt {
			return "system_prompt"
		}
	}
	in.Messages = append(in.Messages, system)
	start := 1
	var memory message
	if object(messages[start], map[string]any{"role": &memory.Role, "content": &memory.Content}) && memory.Role == "system" {
		if !chat.IsWebchatMemoryContext(memory.Content) {
			return "system_prompt"
		}
		in.Messages = append(in.Messages, memory)
		start++
	}
	n := len(messages) - start
	if n < 1 || !toolMode && (n > 41 || n%2 == 0) {
		return "messages"
	}
	history := 0
	exchange := false
	pendingTool := ""
	hasImages := false
	for i, rawMessage := range messages[start:] {
		var m message
		if toolMode {
			if !toolMessage(rawMessage, &m, &history) || i == 0 && m.Role != "user" {
				return "messages"
			}
			// The API serializes each call and its result as an adjacent pair.
			if pendingTool != "" {
				if m.Role != "tool" || m.ToolName != pendingTool {
					return "messages"
				}
				pendingTool = ""
				exchange = true
			} else if m.Role == "tool" {
				return "messages"
			} else if len(m.ToolCalls) != 0 {
				if len(m.ToolCalls) != 1 {
					return "messages"
				}
				pendingTool = m.ToolCalls[0].Function.Name
			}
		} else {
			if i == n-1 && isVisionModel {
				var images []string
				msgOpt := map[string]any{"images": &images}
				if !objectOpt(rawMessage, map[string]any{"role": &m.Role, "content": &m.Content}, msgOpt) || strings.TrimSpace(m.Content) == "" {
					return "messages"
				}
				if _, missingImages := msgOpt["images"]; !missingImages {
					if m.Role != "user" || !validVisionImages(images) {
						return "images"
					}
					m.Images = images
					hasImages = true
				}
			} else {
				if !object(rawMessage, map[string]any{"role": &m.Role, "content": &m.Content}) || strings.TrimSpace(m.Content) == "" {
					return "messages"
				}
			}
			if i%2 == 0 && (m.Role != "user" || len(m.Content) > 8192) || i%2 != 0 && m.Role != "assistant" {
				return "messages"
			}
			if i < n-1 {
				history += len(m.Content)
			}
		}
		in.Messages = append(in.Messages, m)
	}
	if pendingTool != "" || toolMode && !offered && !exchange {
		return "messages"
	}
	if len(raw) > defaultBodyLimit && !hasImages {
		return "body_limit"
	}
	budget := 32 << 10
	if toolMode {
		budget = 192 << 10
	}
	if history > budget {
		return "history_limit"
	}
	return ""
}

func (p *relay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	received := time.Now()
	w.Header().Set("Cache-Control", "no-store")
	reject := func(status int, reason string) {
		w.Header().Set(modeltrace.RelayHeader, modeltrace.Since(received, reason, status).Encode())
		w.WriteHeader(status)
	}
	if r.Method != http.MethodPost || r.URL.Path != "/api/chat" || r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery {
		reject(http.StatusNotFound, "route")
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || r.Header.Get("Origin") != "" || r.Header.Get("Content-Encoding") != "" {
		reject(http.StatusBadRequest, "media")
		return
	}
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	default:
		reject(http.StatusTooManyRequests, "busy")
		return
	}
	bodyLimit := int64(defaultBodyLimit)
	if p.vision != "" {
		bodyLimit = visionBodyLimit
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(visionReadDeadline))
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, bodyLimit))
	if err != nil {
		var tooLarge *http.MaxBytesError
		reason := "body_read"
		if errors.As(err, &tooLarge) {
			reason = "body_limit"
		}
		reject(http.StatusBadRequest, reason)
		return
	}
	var in input
	if reason := in.rejectionWithVision(raw, p.model, p.fast, p.vision); reason != "" {
		reject(http.StatusBadRequest, reason)
		return
	}

	// Rebuild the payload and headers. Provider headers and errors stay local.
	body, err := json.Marshal(in)
	if err != nil {
		reject(http.StatusInternalServerError, "internal")
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, upstream, bytes.NewReader(body))
	if err != nil {
		reject(http.StatusInternalServerError, "internal")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	w.Header().Set(modeltrace.RelayHeader, modeltrace.Since(received, "ok", 0).Encode())
	w.Header().Add("Trailer", modeltrace.OllamaTrailer)
	start := time.Now()
	code, status := "", 0
	defer func() {
		w.Header().Set(modeltrace.OllamaTrailer, modeltrace.Since(start, code, status).Encode())
	}()
	resp, err := p.client.Do(req)
	if err != nil {
		code = modeltrace.TransportCode(err)
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	status = resp.StatusCode
	if status != http.StatusOK {
		code = ollamaHTTPError(status, resp.Body)
		if status == http.StatusTooManyRequests || status == http.StatusNotFound {
			// Preserve the status signals used by admission and routing.
			w.WriteHeader(status)
		} else {
			w.WriteHeader(http.StatusBadGateway)
		}
		return
	}
	code = forward(w, resp.Body, in.Stream)
}

// Re-encode only what webchat consumes. Never forward upstream errors, thought
// fields, tools or headers. A mid-stream failure leaves no completion marker.
func forward(w http.ResponseWriter, body io.Reader, stream bool) string {
	limit := int64(128 << 10)
	if stream {
		w.Header().Set("Content-Type", "application/x-ndjson")
		limit = 2 << 20
	} else {
		w.Header().Set("Content-Type", "application/json")
	}
	bounded := &io.LimitedReader{R: body, N: limit + 1}
	dec := json.NewDecoder(bounded)
	enc := json.NewEncoder(w)
	sent, total := false, 0
	for {
		var chunk struct {
			Prompt             int             `json:"prompt_eval_count,omitempty"`
			Completion         int             `json:"eval_count,omitempty"`
			LoadDuration       int64           `json:"load_duration,omitempty"`
			PromptEvalDuration int64           `json:"prompt_eval_duration,omitempty"`
			EvalDuration       int64           `json:"eval_duration,omitempty"`
			Message            json.RawMessage `json:"message"`
			Done               bool            `json:"done"`
			Error              string          `json:"error,omitempty"`
		}
		err := dec.Decode(&chunk)
		code := ollamaFrameError(err, chunk.Error, bounded.N == 0)
		var m message
		if code == "" {
			// Upstream may attach fields we do not model (thinking, malformed
			// tool_calls). Decode strictly first; on failure keep only the
			// role and content so nothing unvalidated is forwarded.
			if json.Unmarshal(chunk.Message, &m) != nil {
				var plain struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				}
				if json.Unmarshal(chunk.Message, &plain) != nil {
					code = "invalid_response"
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
			Prompt             int     `json:"prompt_eval_count,omitempty"`
			Completion         int     `json:"eval_count,omitempty"`
			LoadDuration       int64   `json:"load_duration,omitempty"`
			PromptEvalDuration int64   `json:"prompt_eval_duration,omitempty"`
			EvalDuration       int64   `json:"eval_duration,omitempty"`
			Message            message `json:"message"`
			Done               bool    `json:"done"`
		}{
			Prompt:             chunk.Prompt,
			Completion:         chunk.Completion,
			LoadDuration:       chunk.LoadDuration,
			PromptEvalDuration: chunk.PromptEvalDuration,
			EvalDuration:       chunk.EvalDuration,
			Message:            m,
			Done:               chunk.Done,
		}
		if code == "" {
			switch {
			case total > 32<<10:
				code = "response_limit"
			case m.Role != "assistant", !stream && !chunk.Done:
				code = "invalid_response"
			}
		}
		if code != "" {
			if !sent {
				w.WriteHeader(http.StatusBadGateway)
			}
			return code
		}
		if !out.Done || out.Prompt <= 0 || out.Completion <= 0 || out.Prompt > 10000000 || out.Completion > 10000000 {
			out.Prompt = 0
			out.Completion = 0
		}
		if !out.Done {
			out.LoadDuration = 0
			out.PromptEvalDuration = 0
			out.EvalDuration = 0
		} else {
			out.LoadDuration = boundOllamaDurationNS(out.LoadDuration)
			out.PromptEvalDuration = boundOllamaDurationNS(out.PromptEvalDuration)
			out.EvalDuration = boundOllamaDurationNS(out.EvalDuration)
		}
		if enc.Encode(out) != nil {
			return "relay_write"
		}
		sent = true
		if !stream || out.Done {
			return "ok"
		}
		if http.NewResponseController(w).Flush() != nil {
			return "relay_write"
		}
	}
}

func boundOllamaDurationNS(ns int64) int64 {
	if ns <= 0 || ns > int64(3*time.Minute) {
		return 0
	}
	return ns
}

// Ollama may report an error in an NDJSON frame even though HTTP succeeded.
func ollamaFrameError(err error, reportedError string, overLimit bool) string {
	var syntax *json.SyntaxError
	var invalid *json.UnmarshalTypeError
	switch {
	case overLimit:
		return "response_limit"
	case err == io.EOF || err == io.ErrUnexpectedEOF:
		return "incomplete_stream"
	case errors.As(err, &syntax), errors.As(err, &invalid):
		return "invalid_response"
	case err != nil:
		return modeltrace.TransportCode(err)
	case reportedError != "":
		return ollamaReportedCode(reportedError, "inference_error")
	default:
		return ""
	}
}

// Some Ollama versions report a more specific cause in a JSON error field.
// Discard the original text, including any names, paths or runner logs.
func ollamaHTTPError(status int, body io.Reader) string {
	fallback := modeltrace.OllamaStatusCode(status)
	if status != http.StatusBadRequest && status != http.StatusInternalServerError {
		return fallback
	}
	var frame struct {
		Error string `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(body, 4096)).Decode(&frame) != nil {
		return fallback
	}
	return ollamaReportedCode(frame.Error, fallback)
}

func ollamaReportedCode(message, fallback string) string {
	switch {
	case strings.HasPrefix(message, "model requires more system memory"):
		return "memory_limit"
	case strings.HasPrefix(message, "model runner has unexpectedly stopped"):
		return "runner_stopped"
	case strings.HasSuffix(message, " does not support tools"):
		return "tools_unsupported"
	default:
		return fallback
	}
}
