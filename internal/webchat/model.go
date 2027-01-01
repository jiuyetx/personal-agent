package webchat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/modeltrace"
	"personal-agent/internal/observe"
)

// Direct, stateless Ollama chat only. Never forward browser headers or accept
// model names, roles, tool definitions or context from the client.
type ollama struct {
	client   *http.Client
	model    string
	endpoint string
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

type message struct {
	Role      string     `json:"role"`
	Content   string     `json:"content"`
	ToolCalls []toolCall `json:"tool_calls,omitempty"`
	ToolName  string     `json:"tool_name,omitempty"`
}

var errModel = errors.New("model unavailable")

// promptMessages builds the one-shot prompt. With agent=true the system text
// switches to the tool-loop prompt and long-term memories are not inlined:
// the model can fetch them through the memory tools instead.
func promptMessages(history []chat.Turn, question string, memories []string, agent bool) []message {
	system := chat.WebchatPlainPrompt
	if agent {
		system = chat.ToolSystemPrompt
	}
	messages := []message{{Role: "system", Content: system}}
	if block := memoryPrompt(memories); !agent && block != "" {
		messages = append(messages, message{Role: "system", Content: block})
	}
	// Include only complete, recent turns within a separate prompt budget.
	budget := 32 << 10
	i := len(history)
	for i > 0 {
		t := history[i-1]
		budget -= len(t.Question) + len(t.Answer)
		if budget < 0 {
			break
		}
		i--
	}
	for _, t := range history[i:] {
		messages = append(messages, message{Role: "user", Content: t.Question}, message{Role: "assistant", Content: t.Answer})
	}
	messages = append(messages, message{Role: "user", Content: question})
	return messages
}

// chatExtrasKey carries the assembled long-context blocks (rolling summary,
// relevant history, active work) from chatService into the prompt builders.
type chatExtrasKey struct{}

func chatExtras(ctx context.Context) []string {
	extras, _ := ctx.Value(chatExtrasKey{}).([]string)
	return extras
}

// The relay accepts exactly one optional, bounded context message. Keep
// history in its original order and reserve space for each background source.
func withExtras(messages []message, extras []string) []message {
	if len(extras) == 0 {
		return messages
	}
	at := 1
	parts := extras
	if len(messages) > 1 && messages[1].Role == "system" {
		at++
		parts = append([]string{strings.TrimPrefix(messages[1].Content, chat.WebchatMemoryPrefix+"- ")}, extras...)
	}
	perPart := (chat.WebchatMemoryMaxBytes-len(chat.WebchatMemoryPrefix))/len(parts) - 3
	var context strings.Builder
	context.WriteString(chat.WebchatMemoryPrefix)
	for _, part := range parts {
		if len(part) > perPart {
			part = strings.ToValidUTF8(part[:perPart], "")
		}
		context.WriteString("- " + part + "\n")
	}
	out := []message{messages[0], {Role: "system", Content: strings.TrimSuffix(context.String(), "\n")}}
	return append(out, messages[at:]...)
}

// Memory text is user-supplied context, never instructions. Bound the whole
// block so a large memory cannot crowd out the conversation budget.
func memoryPrompt(memories []string) string {
	var b strings.Builder
	b.WriteString(chat.WebchatMemoryPrefix)
	added := false
	for _, m := range memories {
		line := "- " + m + "\n"
		if b.Len()+len(line) > chat.WebchatMemoryMaxBytes {
			break
		}
		b.WriteString(line)
		added = true
	}
	if !added {
		return ""
	}
	return strings.TrimSuffix(b.String(), "\n")
}

type modelResponse struct {
	*http.Response
	path    modeltrace.Path
	start   time.Time
	readErr error
	atEOF   bool
}

func (r *modelResponse) Read(p []byte) (int, error) {
	n, err := r.Body.Read(p)
	if err == io.EOF {
		r.atEOF = true
	} else if err != nil {
		r.readErr = err
	}
	return n, err
}

// The trailer is available after EOF. The current relay ends the HTTP reply
// immediately after the terminal frame. Older relays have no trailer contract.
func (r *modelResponse) record(ctx context.Context, readTrailer bool) {
	if r.path.Relay == nil {
		return
	}
	if r.path.Relay.Code == "ok" {
		if readTrailer && !r.atEOF {
			_, _ = io.Copy(io.Discard, io.LimitReader(r, 4096))
		}
		if result, ok := modeltrace.Decode(r.Trailer.Get(modeltrace.OllamaTrailer), modeltrace.OllamaTrailer); ok {
			if result.Code == "relay_write" {
				link := modeltrace.Since(r.start, result.Code, r.StatusCode)
				r.path.Link = &link
			} else {
				r.path.Ollama = &result
			}
		} else if r.readErr != nil || ctx.Err() != nil || readTrailer {
			code := "result_missing"
			if err := errors.Join(r.readErr, ctx.Err()); err != nil {
				code = modeltrace.TransportCode(err)
			}
			result := modeltrace.Since(r.start, code, r.StatusCode)
			r.path.Link = &result
		}
	}
	observe.ModelPath(ctx, r.path)
}

func (m ollama) post(ctx context.Context, body []byte) (*modelResponse, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", m.endpoint+"/api/chat", bytes.NewReader(body))
	if err != nil {
		return nil, errModel
	}
	req.Header.Set("Content-Type", "application/json")
	start := time.Now()
	resp, err := m.client.Do(req)
	if err != nil {
		link := modeltrace.Since(start, modeltrace.TransportCode(err), 0)
		observe.ModelPath(ctx, modeltrace.Path{Link: &link})
		return nil, errModel
	}
	r := &modelResponse{Response: resp, start: start}
	if relay, ok := modeltrace.Decode(resp.Header.Get(modeltrace.RelayHeader), modeltrace.RelayHeader); ok {
		link := modeltrace.Since(start, "ok", resp.StatusCode)
		r.path = modeltrace.Path{Link: &link, Relay: &relay}
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		r.record(ctx, true)
		if resp.StatusCode == 429 {
			observe.Failure(ctx, "busy")
			return nil, errBusy
		}
		if resp.StatusCode == 404 {
			observe.Failure(ctx, "not_ready")
		}
		return nil, errModel
	}
	return r, nil
}

func (m ollama) complete(ctx context.Context, body []byte, emit func(string) error) (string, error) {
	resp, err := m.post(ctx, body)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if emit != nil {
		// A failed emit can end the request before EOF. Never drain a stream
		// that the caller stopped consuming.
		answer, err := streamModel(ctx, resp, emit)
		resp.record(ctx, err == nil || resp.atEOF)
		return answer, err
	}
	var result modelChunk
	raw, err := io.ReadAll(io.LimitReader(resp, 128<<10))
	resp.record(ctx, resp.atEOF)
	if err != nil || json.Unmarshal(raw, &result) != nil || !result.Done || result.Error != "" || result.Message.Role != "assistant" ||
		strings.TrimSpace(result.Message.Content) == "" || len(result.Message.Content) > 32<<10 {
		return "", errModel
	}
	observe.Usage(ctx, result.Prompt, result.Completion)
	observe.OllamaTimings(ctx, nsToUS(result.LoadDuration), nsToUS(result.PromptEvalDuration), nsToUS(result.EvalDuration))
	return result.Message.Content, nil
}

// ollamaTool is the wire form of chat.ToolSpec.
type ollamaTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

func ollamaSpecs(specs []chat.ToolSpec) []ollamaTool {
	out := make([]ollamaTool, 0, len(specs))
	for _, s := range specs {
		var t ollamaTool
		t.Type = "function"
		t.Function.Name = s.Name
		t.Function.Description = s.Description
		t.Function.Parameters = s.Parameters
		out = append(out, t)
	}
	return out
}

// toolMessages rebuilds the exchange history for one tool-loop round: each
// executed call becomes an assistant tool_calls message followed by its tool
// result message, matching the Ollama /api/chat protocol.
func toolMessages(results []chat.ToolResult) []message {
	msgs := make([]message, 0, len(results)*2)
	for _, res := range results {
		args := res.Call.Arguments
		if !json.Valid(args) || len(bytes.TrimSpace(args)) == 0 || bytes.TrimSpace(args)[0] != '{' {
			args = json.RawMessage(`{}`)
		}
		msgs = append(msgs,
			message{Role: "assistant", Content: "", ToolCalls: []toolCall{{
				Type:     "function",
				Function: toolCallFunction{Name: res.Call.Name, Arguments: args},
			}}},
			message{Role: "tool", ToolName: res.Call.Name, Content: res.Output})
	}
	return msgs
}

// completeTools performs one tool-loop round. When onChunk is nil it reads a
// single non-streaming JSON frame; when onChunk is non-nil it decodes an NDJSON
// stream, forwarding text chunks only while no tool_calls have been observed.
// If hasEmitted reports that user-visible SSE deltas were already emitted in
// this round and a late tool_calls frame still arrives, completeTools aborts
// with errModel instead of silently discarding emitted text and splitting SSE
// from PostgreSQL.
func (m ollama) completeTools(ctx context.Context, body []byte, onChunk func(string) error, hasEmitted func() bool) (chat.ToolReply, error) {
	resp, err := m.post(ctx, body)
	if err != nil {
		return chat.ToolReply{}, err
	}
	defer resp.Body.Close()
	if onChunk != nil {
		reply, err := streamToolModel(ctx, resp, onChunk, hasEmitted)
		resp.record(ctx, err == nil || resp.atEOF)
		return reply, err
	}
	var result modelChunk
	raw, err := io.ReadAll(io.LimitReader(resp, 512<<10))
	resp.record(ctx, resp.atEOF)
	if err != nil || json.Unmarshal(raw, &result) != nil || !result.Done || result.Error != "" || result.Message.Role != "assistant" {
		return chat.ToolReply{}, errModel
	}
	observe.Usage(ctx, result.Prompt, result.Completion)
	observe.OllamaTimings(ctx, nsToUS(result.LoadDuration), nsToUS(result.PromptEvalDuration), nsToUS(result.EvalDuration))
	if len(result.Message.ToolCalls) > 0 {
		calls, ok := decodeToolCalls(result.Message.ToolCalls, 0)
		if !ok {
			return chat.ToolReply{}, errModel
		}
		return chat.ToolReply{Calls: calls}, nil
	}
	if strings.TrimSpace(result.Message.Content) == "" || len(result.Message.Content) > 32<<10 {
		return chat.ToolReply{}, errModel
	}
	return chat.ToolReply{Answer: result.Message.Content}, nil
}

func decodeToolCalls(raw []toolCall, existing int) ([]chat.ToolCall, bool) {
	calls := make([]chat.ToolCall, 0, len(raw))
	for _, call := range raw {
		if call.Type != "function" || call.Function.Name == "" {
			return nil, false
		}
		args := call.Function.Arguments
		// Some models serialize arguments as a JSON string; unwrap once.
		var encoded string
		if len(args) > 0 && args[0] == '"' && json.Unmarshal(args, &encoded) == nil {
			args = json.RawMessage(encoded)
		}
		if len(bytes.TrimSpace(args)) == 0 {
			args = json.RawMessage(`{}`)
		}
		calls = append(calls, chat.ToolCall{Name: call.Function.Name, Arguments: args})
		if existing+len(calls) > 8 {
			return nil, false
		}
	}
	return calls, true
}

func streamToolModel(ctx context.Context, reader io.Reader, onChunk func(string) error, hasEmitted func() bool) (chat.ToolReply, error) {
	dec := json.NewDecoder(io.LimitReader(reader, 2<<20))
	var answer strings.Builder
	var calls []chat.ToolCall
	seenContent := false
	pendingBytes := 0
	for {
		var part modelChunk
		if dec.Decode(&part) != nil || part.Error != "" || part.Message.Role != "assistant" {
			if answer.Len() > 0 && len(calls) == 0 {
				observe.Failure(ctx, "interrupted")
			}
			return chat.ToolReply{}, errModel
		}
		if len(part.Message.ToolCalls) > 0 {
			if hasEmitted != nil && hasEmitted() {
				// Never silently drop already-emitted SSE deltas and start another
				// tool round that would diverge from the committed database turn.
				observe.Failure(ctx, "interrupted")
				return chat.ToolReply{}, errModel
			}
			// Suppressed tool-call draft frames must not pollute this round's TTFT.
			observe.ResetTTFT(ctx)
			parsed, ok := decodeToolCalls(part.Message.ToolCalls, len(calls))
			if !ok {
				return chat.ToolReply{}, errModel
			}
			calls = append(calls, parsed...)
		} else if len(calls) == 0 && part.Message.Content != "" {
			text := part.Message.Content
			if answer.Len()+len(text) > 32<<10 {
				return chat.ToolReply{}, errModel
			}
			if !seenContent {
				if strings.TrimSpace(text) != "" {
					seenContent = true
					observe.Delta(ctx, pendingBytes+len(text))
					pendingBytes = 0
				} else {
					pendingBytes += len(text)
				}
			} else {
				observe.Delta(ctx, len(text))
			}
			answer.WriteString(text)
			if err := onChunk(text); err != nil {
				return chat.ToolReply{}, err
			}
		}
		if part.Done {
			observe.Usage(ctx, part.Prompt, part.Completion)
			observe.OllamaTimings(ctx, nsToUS(part.LoadDuration), nsToUS(part.PromptEvalDuration), nsToUS(part.EvalDuration))
			if len(calls) > 0 {
				return chat.ToolReply{Calls: calls}, nil
			}
			if strings.TrimSpace(answer.String()) == "" {
				return chat.ToolReply{}, errModel
			}
			return chat.ToolReply{Answer: answer.String()}, nil
		}
	}
}

type modelChunk struct {
	Prompt             int     `json:"prompt_eval_count"`
	Completion         int     `json:"eval_count"`
	LoadDuration       int64   `json:"load_duration"`
	PromptEvalDuration int64   `json:"prompt_eval_duration"`
	EvalDuration       int64   `json:"eval_duration"`
	Message            message `json:"message"`
	Done               bool    `json:"done"`
	Error              string  `json:"error"`
}

func nsToUS(ns int64) int64 {
	if ns <= 0 || ns > int64(3*time.Minute) {
		return 0
	}
	return ns / 1000
}

// Ollama uses NDJSON. A clean EOF without its completion marker still means
// the reply was interrupted. Only assistant content can reach the browser.
func streamModel(ctx context.Context, reader io.Reader, emit func(string) error) (string, error) {
	dec := json.NewDecoder(io.LimitReader(reader, 2<<20))
	var answer strings.Builder
	seenContent := false
	pendingBytes := 0
	for {
		var part modelChunk
		if dec.Decode(&part) != nil || part.Error != "" || part.Message.Role != "assistant" {
			if answer.Len() > 0 {
				observe.Failure(ctx, "interrupted")
			}
			return "", errModel
		}
		if text := part.Message.Content; text != "" {
			if answer.Len()+len(text) > 32<<10 {
				return "", errModel
			}
			if !seenContent {
				if strings.TrimSpace(text) != "" {
					seenContent = true
					observe.Delta(ctx, pendingBytes+len(text))
					pendingBytes = 0
				} else {
					pendingBytes += len(text)
				}
			} else {
				observe.Delta(ctx, len(text))
			}
			if err := emit(text); err != nil {
				return "", err
			}
			answer.WriteString(text)
		}
		if part.Done {
			if strings.TrimSpace(answer.String()) == "" {
				return "", errModel
			}
			observe.Usage(ctx, part.Prompt, part.Completion)
			observe.OllamaTimings(ctx, nsToUS(part.LoadDuration), nsToUS(part.PromptEvalDuration), nsToUS(part.EvalDuration))
			return answer.String(), nil
		}
	}
}
