// Package semantic defines the fixed embedding protocol and the retrieval contract.
package semantic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"time"

	"personal-agent/internal/observe"
)

const Model = "qwen3-embedding:0.6b"
const Dimensions = 1024
const Batch = 12

type Doc struct {
	Text     string
	MemoryID int64
}
type Scorer interface {
	Scores(context.Context, string, []Doc) ([]float64, error)
}
type Client struct{ URL, Key string }

var httpClient = &http.Client{Transport: &http.Transport{IdleConnTimeout: time.Minute}, Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
var unavailable = errors.New("向量服务未就绪或返回格式异常")

func (c Client) Embed(ctx context.Context, texts []string) (out [][]float32, err error) {
	now := time.Now()
	defer func() { observe.Step(ctx, "embedding", now, err, len(texts)) }()
	if len(texts) == 0 || len(texts) > Batch {
		return nil, unavailable
	}
	for _, s := range texts {
		if s == "" || len([]rune(s)) > 2200 {
			return nil, unavailable
		}
	}
	endpoint := "http://127.0.0.1:11434/api/embed"
	if c.URL != "" {
		if c.Key == "" {
			return nil, unavailable
		}
		endpoint = c.URL + "/embed"
	}
	raw, _ := json.Marshal(map[string]any{"model": Model, "input": texts, "truncate": false})
	req, e := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(raw))
	if e != nil {
		return nil, e
	}
	req.Header.Set("Content-Type", "application/json")
	if c.URL != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	resp, e := httpClient.Do(req)
	if e != nil {
		return nil, unavailable
	}
	defer resp.Body.Close()
	var result struct{ Embeddings [][]float32 }
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result) != nil || len(result.Embeddings) != len(texts) {
		return nil, unavailable
	}
	for _, v := range result.Embeddings {
		var norm float64
		for _, x := range v {
			norm += float64(x * x)
		}
		if len(v) != Dimensions || math.Abs(norm-1) > 0.05 {
			return nil, unavailable
		}
	}
	return result.Embeddings, nil
}
