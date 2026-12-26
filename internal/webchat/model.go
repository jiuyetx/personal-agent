package webchat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// Direct, stateless Ollama chat only. Never forward browser headers or accept
// model names, roles, tool definitions or context from the client.
type ollama struct {
	client   *http.Client
	model    string
	endpoint string
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

var errModel = errors.New("model unavailable")

// complete returns the answer and the provider's measured token total, or 0
// when the upstream did not report usage.
func (m ollama) complete(ctx context.Context, history []turn, question string, emit func(string) error) (string, int, error) {
	messages := []message{{"system", "You are a chat assistant. You have no tools or access to files, notes, accounts or other conversations."}}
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
		messages = append(messages, message{"user", t.Question}, message{"assistant", t.Answer})
	}
	messages = append(messages, message{"user", question})
	body, err := json.Marshal(map[string]any{"model": m.model, "messages": messages, "stream": emit != nil, "think": false, "options": map[string]int{"num_predict": 2048}})
	if err != nil {
		return "", 0, errModel
	}
	req, err := http.NewRequestWithContext(ctx, "POST", m.endpoint+"/api/chat", bytes.NewReader(body))
	if err != nil {
		return "", 0, errModel
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		return "", 0, errModel
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, errModel
	}
	if emit != nil {
		return streamModel(resp.Body, emit)
	}
	var result modelChunk
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 128<<10))
	if err != nil || json.Unmarshal(raw, &result) != nil || !result.Done || result.Error != "" || result.Message.Role != "assistant" ||
		strings.TrimSpace(result.Message.Content) == "" || len(result.Message.Content) > 32<<10 {
		return "", 0, errModel
	}
	return result.Message.Content, result.PromptEvalCount + result.EvalCount, nil
}

type modelChunk struct {
	Message         message `json:"message"`
	Done            bool    `json:"done"`
	Error           string  `json:"error"`
	PromptEvalCount int     `json:"prompt_eval_count"`
	EvalCount       int     `json:"eval_count"`
}

// Ollama uses NDJSON. A clean EOF without its completion marker still means
// the reply was interrupted. Only assistant content can reach the browser.
func streamModel(reader io.Reader, emit func(string) error) (string, int, error) {
	dec := json.NewDecoder(io.LimitReader(reader, 2<<20))
	var answer strings.Builder
	for {
		var part modelChunk
		if dec.Decode(&part) != nil || part.Error != "" || part.Message.Role != "assistant" {
			return "", 0, errModel
		}
		if text := part.Message.Content; text != "" {
			if answer.Len()+len(text) > 32<<10 {
				return "", 0, errModel
			}
			if err := emit(text); err != nil {
				return "", 0, err
			}
			answer.WriteString(text)
		}
		if part.Done {
			if strings.TrimSpace(answer.String()) == "" {
				return "", 0, errModel
			}
			return answer.String(), part.PromptEvalCount + part.EvalCount, nil
		}
	}
}
