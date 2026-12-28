package bark

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"personal-agent/internal/notify"
)

type received struct {
	payload map[string]any
}

func server(t *testing.T, status int, body string, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/push" || r.Method != http.MethodPost {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		var p map[string]any
		if json.Unmarshal(raw, &p) != nil {
			t.Errorf("non-JSON body: %s", raw)
		}
		if hits != nil {
			hits.Add(1)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
		_ = p
	}))
}

func newClient(t *testing.T, url string) *Client {
	t.Helper()
	c, err := New(Config{Server: url, DeviceKey: "test-key", Group: "g", Page: "https://pa.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestPushPayload(t *testing.T) {
	var got atomic.Int32
	var payload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &payload)
		got.Add(1)
		_, _ = w.Write([]byte(`{"code":200,"message":"success"}`))
	}))
	defer srv.Close()
	c := newClient(t, srv.URL)
	err := c.Push(context.Background(), notify.Notice{
		ID: "e1", Level: notify.TimeSensitive, Title: "后台任务 t-1",
		Body: "line one\nline\ttwo‮evil", URL: "",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Load() != 1 {
		t.Fatalf("expected 1 request, got %d", got.Load())
	}
	if payload["device_key"] != "test-key" || payload["group"] != "g" || payload["level"] != "timeSensitive" {
		t.Fatalf("bad payload: %v", payload)
	}
	if payload["url"] != "https://pa.example.com" {
		t.Fatalf("expected configured page URL, got %v", payload["url"])
	}
	body, _ := payload["body"].(string)
	if strings.ContainsAny(body, "\n\t") || strings.Contains(body, "‮") {
		t.Fatalf("body not sanitized: %q", body)
	}
	if !strings.Contains(body, "line one line two evil") {
		t.Fatalf("unexpected body: %q", body)
	}
	if payload["ttl"].(float64) != defaultTTL {
		t.Fatalf("unexpected ttl: %v", payload["ttl"])
	}
}

func TestPushDedup(t *testing.T) {
	var hits atomic.Int32
	srv := server(t, http.StatusOK, `{"code":200,"message":"success"}`, &hits)
	defer srv.Close()
	c := newClient(t, srv.URL)
	n := notify.Notice{ID: "same", Level: notify.Active, Title: "t", Body: "b"}
	for i := 0; i < 3; i++ {
		if err := c.Push(context.Background(), n); err != nil {
			t.Fatal(err)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("dedup failed: %d requests", hits.Load())
	}
	// A distinct ID still goes through.
	n.ID = "other"
	if err := c.Push(context.Background(), n); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 2 {
		t.Fatalf("expected 2 requests, got %d", hits.Load())
	}
}

func TestPushRetryThenSuccess(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"code":502}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":200,"message":"success"}`))
	}))
	defer srv.Close()
	c := newClient(t, srv.URL)
	if err := c.Push(context.Background(), notify.Notice{ID: "r", Title: "t", Body: "b"}); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 2 {
		t.Fatalf("expected retry, got %d requests", hits.Load())
	}
}

func TestPushRejectsWithoutRetry(t *testing.T) {
	var hits atomic.Int32
	srv := server(t, http.StatusOK, `{"code":400,"message":"bad device_key"}`, &hits)
	defer srv.Close()
	c := newClient(t, srv.URL)
	err := c.Push(context.Background(), notify.Notice{Title: "t", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "bad device_key") {
		t.Fatalf("expected rejection error, got %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("non-retryable error was retried: %d requests", hits.Load())
	}
	if strings.Contains(err.Error(), "test-key") {
		t.Fatal("error leaked device key")
	}
}

func TestPushTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
	}))
	defer srv.Close()
	c, err := New(Config{Server: srv.URL, DeviceKey: "k", Timeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := c.Push(ctx, notify.Notice{Title: "t", Body: "b"}); err == nil {
		t.Fatal("expected timeout error")
	}
}

func TestNewRequiresDeviceKey(t *testing.T) {
	if _, err := New(Config{Server: "https://api.day.app"}); err == nil {
		t.Fatal("expected error without device key")
	}
	if _, err := New(Config{Server: "ftp://x", DeviceKey: "k"}); err == nil {
		t.Fatal("expected error for bad scheme")
	}
}
