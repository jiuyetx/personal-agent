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

func headerTokens(h http.Header, name string) int {
	n, e := strconv.Atoi(h.Get(name))
	if e != nil || n <= 0 || n > 10000000 {
		return 0
	}
	return n
}

func (b Bridge) Complete(ctx context.Context, r Request) (string, error) {
	raw, e := json.Marshal(r)
	if e != nil {
		return "", e
	}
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
	resp, e := private.Do(req)
	if e != nil {
		settle(0)
		return "", Offline
	}
	defer resp.Body.Close()
	if b.ObserveQueue != nil {
		if ms, err := strconv.ParseUint(resp.Header.Get("X-PA-Queue-Ms"), 10, 32); err == nil {
			b.ObserveQueue(time.Duration(ms) * time.Millisecond)
		}
	}
	if resp.StatusCode == 422 && (r.PlanSearch || r.PlanMemory) {
		settle(0)
		return "", nil
	}
	if resp.StatusCode == 429 {
		settle(0)
		return "", Busy
	}
	if resp.StatusCode == 424 {
		settle(0)
		return "", NotReady
	}
	if resp.StatusCode != 200 {
		settle(0)
		return "", Offline
	}
	data, e := io.ReadAll(io.LimitReader(resp.Body, 128<<10))
	actual := input + budget.Estimate(len(data))
	if in, out := headerTokens(resp.Header, "X-PA-Input"), headerTokens(resp.Header, "X-PA-Output"); in > 0 && out > 0 {
		actual = in + out
	}
	settle(actual)
	if e != nil || strings.TrimSpace(string(data)) == "" {
		return "", Offline
	}
	return string(data), nil
}
