package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"personal-agent/internal/budget"
	"personal-agent/internal/observe"
)

var Offline = errors.New("Mac 或本地模型暂不可用，请稍后重试。提醒和 /search 仍可用")
var Busy = errors.New("本地模型排队已满或等待超时")
var NotReady = errors.New("本地模型还未就绪，请等下载完成后重试")

type Bridge struct {
	URL, Key string
	// Budget shares the distributed token budget; nil leaves calls unlimited.
	Budget *budget.Limiter `json:"-"`
	// ObserveQueue receives gateway admission time only when reported.
	// A missing header must not be treated as zero waiting time.
	ObserveQueue func(time.Duration) `json:"-"`
}

func PrivateClient() *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext, IdleConnTimeout: time.Minute}, Timeout: 150 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

var private = PrivateClient()

func (b Bridge) request(ctx context.Context, r Request, raw []byte, primary bool, retry *bool) (string, error) {
	input := budget.Estimate(len(raw))
	settle, ok := b.Budget.Acquire(ctx, input)
	if !ok {
		return "", budget.ErrBudget
	}
	req, e := http.NewRequestWithContext(ctx, "POST", b.URL+"/chat", bytes.NewReader(raw))
	if e != nil {
		settle(0)
		return "", Offline
	}
	req.Header.Set("Authorization", "Bearer "+b.Key)
	req.Header.Set("Content-Type", "application/json")
	if primary {
		req.Header.Set("X-PA-Primary", "1")
	}
	if id := observe.TraceID(ctx); id != "" {
		req.Header.Set("X-PA-Trace", id)
	}
	resp, e := private.Do(req)
	if e != nil {
		settle(0)
		return "", Offline
	}
	defer resp.Body.Close()
	tier := resp.Header.Get("X-PA-Tier")
	parse := func(key string) int {
		v, e := strconv.ParseUint(resp.Header.Get(key), 10, 31)
		if e != nil {
			return 0
		}
		return int(v)
	}
	observe.Gateway(ctx, tier, int64(parse("X-PA-Queue-Ms"))*1000, primary)
	observe.Usage(ctx, parse("X-PA-Input"), parse("X-PA-Output"))
	*retry = !primary && tier == "fast" && (resp.StatusCode == 422 || resp.StatusCode == 424 || resp.StatusCode >= 500)
	if b.ObserveQueue != nil {
		if ms, err := strconv.ParseUint(resp.Header.Get("X-PA-Queue-Ms"), 10, 32); err == nil {
			b.ObserveQueue(time.Duration(ms) * time.Millisecond)
		}
	}
	if resp.StatusCode == 422 && (r.PlanSearch || r.PlanMemory) {
		observe.Failure(ctx, "invalid")
		settle(0)
		return "", nil
	}
	if resp.StatusCode == 429 {
		observe.Failure(ctx, "busy")
		settle(0)
		return "", Busy
	}
	if resp.StatusCode == 424 {
		observe.Failure(ctx, "not_ready")
		settle(0)
		return "", NotReady
	}
	if resp.StatusCode != 200 {
		settle(0)
		return "", Offline
	}
	// A gateway that predates streaming ignores the flag and answers with a
	// plain body; only an NDJSON content type takes the delta path.
	if r.Stream && strings.HasPrefix(resp.Header.Get("Content-Type"), "application/x-ndjson") {
		return streamAnswer(ctx, resp.Body, settle, input)
	}
	data, e := io.ReadAll(io.LimitReader(resp.Body, 128<<10))
	actual := input + budget.Estimate(len(data))
	if in, out := parse("X-PA-Input"), parse("X-PA-Output"); in > 0 && out > 0 {
		actual = in + out
	}
	settle(actual)
	if e != nil || strings.TrimSpace(string(data)) == "" {
		return "", Offline
	}
	return string(data), nil
}

// streamChunk mirrors the Ollama NDJSON frame the bridge relays: assistant
// content deltas plus a terminal frame carrying evaluation counters.
type streamChunk struct {
	Prompt     int    `json:"prompt_eval_count"`
	Completion int    `json:"eval_count"`
	Done       bool   `json:"done"`
	Error      string `json:"error"`
	Message    struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"message"`
}

// streamAnswer consumes a relayed NDJSON reply, reports each fragment to the
// context's delta sink and settles the budget with the final counters.
func streamAnswer(ctx context.Context, body io.Reader, settle func(int), input int) (string, error) {
	emit := deltaSink(ctx)
	dec := json.NewDecoder(io.LimitReader(body, 4<<20))
	var answer strings.Builder
	var prompt, completion int
	for {
		var part streamChunk
		if dec.Decode(&part) != nil || part.Error != "" || part.Message.Role != "assistant" {
			// An interrupted stream still consumed tokens; settle the partial
			// estimate instead of releasing the reservation for free.
			settle(input + budget.Estimate(answer.Len()))
			return "", Offline
		}
		if text := part.Message.Content; text != "" {
			if answer.Len()+len(text) > 128<<10 {
				settle(input + budget.Estimate(answer.Len()))
				return "", Offline
			}
			observe.Delta(ctx, len(text))
			if emit != nil {
				emit(text)
			}
			answer.WriteString(text)
		}
		if part.Done {
			prompt, completion = part.Prompt, part.Completion
			break
		}
	}
	text := answer.String()
	if strings.TrimSpace(text) == "" {
		settle(0)
		return "", Offline
	}
	if prompt > 0 && completion > 0 {
		observe.Usage(ctx, prompt, completion)
		settle(prompt + completion)
	} else {
		settle(input + budget.Estimate(len(text)))
	}
	return text, nil
}
