package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestOptionalFastModelAndCounters(t *testing.T) {
	t.Setenv("WEBCHAT_FAST_MODEL", "light")
	p := newRelay(sampleModel)
	p.client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(req.Body)
		if !strings.Contains(string(raw), `"model":"light"`) {
			t.Error("wrong route")
		}
		data := `{"message":{"role":"assistant","content":"ok"},"prompt_eval_count":12,"eval_count":5,"done":false}
{"message":{"role":"assistant","content":""},"prompt_eval_count":42,"eval_count":7,"done":true,"debug":"private"}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	body := strings.Replace(sample(true), sampleModel, "light", 1)
	w := invoke(p, "POST", "/api/chat", body)
	s := w.Body.String()
	if w.Code != 200 || strings.Contains(s, "private") || strings.Count(s, "prompt_eval_count") != 1 || !strings.Contains(s, `"prompt_eval_count":42`) || !strings.Contains(s, `"eval_count":7`) {
		t.Fatal(w.Code, s)
	}
	if invoke(p, "POST", "/api/chat", strings.Replace(body, "light", "other", 1)).Code != 400 {
		t.Fatal("unexpected model accepted")
	}
}
