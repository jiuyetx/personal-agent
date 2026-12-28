// Package bark delivers notify.Notice values through a Bark server
// (https://github.com/Finb/Bark). The device_key is a delivery credential:
// it stays in Config, is sent only in the request body, and is never logged
// or included in errors.
package bark

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"

	"personal-agent/internal/notify"
)

// Config locates one Bark installation and one device. Server defaults to the
// public api.day.app; self-hosted servers may use plain http on a trusted
// network.
type Config struct {
	Server      string // e.g. https://api.day.app
	DeviceKey   string
	Group       string // optional notification group on the phone
	Page        string // optional URL attached to every notice
	Timeout     time.Duration
	DedupWindow time.Duration
}

// Client is a notify.Notifier backed by Bark's POST /push endpoint.
type Client struct {
	cfg  Config
	http *http.Client

	mu   sync.Mutex
	seen map[string]time.Time
}

const (
	defaultServer  = "https://api.day.app"
	defaultGroup   = "personal-agent"
	defaultTimeout = 4 * time.Second
	defaultTTL     = 3600
	dedupWindow    = time.Hour
	dedupCapacity  = 1024
	maxBodyRunes   = 500
	maxTitleRunes  = 100
)

// New validates cfg and returns a ready client. DeviceKey is required.
func New(cfg Config) (*Client, error) {
	cfg.Server = strings.TrimRight(strings.TrimSpace(cfg.Server), "/")
	if cfg.Server == "" {
		cfg.Server = defaultServer
	}
	u, err := url.Parse(cfg.Server)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("bark: invalid server URL")
	}
	cfg.DeviceKey = strings.TrimSpace(cfg.DeviceKey)
	if cfg.DeviceKey == "" {
		return nil, errors.New("bark: device key required")
	}
	if cfg.Group == "" {
		cfg.Group = defaultGroup
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	if cfg.DedupWindow <= 0 {
		cfg.DedupWindow = dedupWindow
	}
	return &Client{
		cfg:  cfg,
		http: &http.Client{Timeout: cfg.Timeout},
		seen: make(map[string]time.Time),
	}, nil
}

// Push posts one notice. Delivery is best-effort: transport errors and
// Bark-side rejections are returned to the caller, which logs and drops them.
// A repeated Notice.ID inside the dedup window is skipped silently.
func (c *Client) Push(ctx context.Context, n notify.Notice) error {
	if n.ID != "" && c.duplicate(n.ID) {
		return nil
	}
	level := n.Level
	if level == "" {
		level = notify.Active
	}
	ttl := n.TTL
	if ttl <= 0 {
		ttl = defaultTTL
	}
	payload := map[string]any{
		"device_key": c.cfg.DeviceKey,
		"title":      clip(n.Title, maxTitleRunes),
		"body":       clip(n.Body, maxBodyRunes),
		"level":      string(level),
		"group":      c.cfg.Group,
		"ttl":        ttl,
	}
	page := n.URL
	if page == "" {
		page = c.cfg.Page
	}
	if page != "" {
		payload["url"] = page
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	endpoint := c.cfg.Server + "/push"
	// One retry covers transient network errors and Bark-side 5xx/429 without
	// turning a best-effort ping into a polling storm.
	var last error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
		}
		err = c.post(ctx, endpoint, raw)
		if err == nil {
			return nil
		}
		last = err
		if !retryable(err) {
			break
		}
	}
	// Release the dedup slot so a caller retry can try again later.
	if n.ID != "" {
		c.release(n.ID)
	}
	return last
}

// apiError marks Bark responses that are worth a single retry.
type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string { return fmt.Sprintf("bark: %s", e.msg) }

func retryable(err error) bool {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.status == http.StatusTooManyRequests || ae.status >= 500
	}
	return true // transport errors are transient by definition here
}

func (c *Client) post(ctx context.Context, endpoint string, raw []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return err
	}
	var out struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &out) != nil {
		return &apiError{status: resp.StatusCode, msg: fmt.Sprintf("unexpected response (HTTP %d)", resp.StatusCode)}
	}
	if resp.StatusCode != http.StatusOK || out.Code != 200 {
		return &apiError{status: resp.StatusCode, msg: fmt.Sprintf("push rejected (code %d): %s", out.Code, out.Message)}
	}
	return nil
}

// duplicate reports whether id was already pushed inside the dedup window and
// records it. Callers get at-least-once semantics from retried state
// transitions; this collapses them to one notification.
func (c *Client) duplicate(id string) bool {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, at := range c.seen {
		if now.Sub(at) > c.cfg.DedupWindow {
			delete(c.seen, k)
		}
	}
	if _, ok := c.seen[id]; ok {
		return true
	}
	if len(c.seen) >= dedupCapacity {
		c.seen = make(map[string]time.Time)
	}
	c.seen[id] = now
	return false
}

func (c *Client) release(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.seen, id)
}

// clip flattens control and bidi characters, collapses whitespace and bounds
// the result to n runes so notifications stay readable and payload-safe.
func clip(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return ' '
		}
		return r
	}, s)
	chars := []rune(strings.Join(strings.Fields(s), " "))
	return string(chars[:min(n, len(chars))])
}
