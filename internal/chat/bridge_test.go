package chat

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBridgeStreamDeltas(t *testing.T) {
	var streamed bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("bad request")
		}
		streamed, _ = body["stream"].(bool)
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Write([]byte(`{"message":{"role":"assistant","content":"你"},"done":false}` + "\n" +
			`{"message":{"role":"assistant","content":"好"},"done":false}` + "\n" +
			`{"message":{"role":"assistant","content":""},"done":true,"prompt_eval_count":10,"eval_count":4}` + "\n"))
	}))
	defer srv.Close()
	var deltas []string
	ctx := WithDelta(t.Context(), func(s string) { deltas = append(deltas, s) })
	text, err := (Bridge{URL: srv.URL, Key: "k"}).Complete(ctx, Request{Question: "hi"})
	if err != nil || text != "你好" {
		t.Fatalf("%v %q", err, text)
	}
	if !streamed {
		t.Fatal("stream flag not sent")
	}
	if strings.Join(deltas, "") != "你好" || len(deltas) != 2 {
		t.Fatal(deltas)
	}
}

func TestBridgeStreamFallbackPlain(t *testing.T) {
	// A gateway without streaming support ignores the flag and answers plain.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte("完整回复"))
	}))
	defer srv.Close()
	var deltas int
	ctx := WithDelta(t.Context(), func(string) { deltas++ })
	text, err := (Bridge{URL: srv.URL, Key: "k"}).Complete(ctx, Request{Question: "hi"})
	if err != nil || text != "完整回复" {
		t.Fatalf("%v %q", err, text)
	}
	if deltas != 0 {
		t.Fatal("plain reply produced deltas", deltas)
	}
}

func TestBridgeStreamSkipsStructuredStages(t *testing.T) {
	for _, r := range []Request{
		{Question: "q", Stage: "summarize"},
		{Question: "q", PlanSearch: true},
		{Question: "q", Stage: "coach"},
	} {
		var streamed any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			streamed = body["stream"]
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Write([]byte("ok"))
		}))
		ctx := WithDelta(t.Context(), func(string) {})
		if _, err := (Bridge{URL: srv.URL, Key: "k"}).Complete(ctx, r); err != nil {
			t.Fatal(err)
		}
		srv.Close()
		if streamed == true {
			t.Fatalf("structured stage streamed: %+v", r)
		}
	}
}

func TestBridgeStreamInterrupted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Write([]byte(`{"message":{"role":"assistant","content":"半截"},"done":false}` + "\n"))
	}))
	defer srv.Close()
	var deltas []string
	ctx := WithDelta(t.Context(), func(s string) { deltas = append(deltas, s) })
	if _, err := (Bridge{URL: srv.URL, Key: "k"}).Complete(ctx, Request{Question: "hi"}); err != Offline {
		t.Fatal(err)
	}
	if strings.Join(deltas, "") != "半截" {
		t.Fatal(deltas)
	}
}
