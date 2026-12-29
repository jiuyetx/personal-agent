// Package modeltrace defines the bounded diagnostics shared by Webchat and its
// private model relay. It carries no request IDs, payloads or error strings.
package modeltrace

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	RelayHeader   = "X-Pa-Relay-Trace"
	OllamaTrailer = "X-Pa-Ollama-Trace"
)

type Result struct {
	Code     string `json:"code"`
	Duration int64  `json:"duration_us"`
	Status   int    `json:"http_status,omitempty"`
}

type Path struct {
	Link   *Result `json:"link,omitempty"`
	Relay  *Result `json:"relay,omitempty"`
	Ollama *Result `json:"ollama,omitempty"`
}

func Since(start time.Time, code string, status int) Result {
	return Result{Code: code, Duration: time.Since(start).Microseconds(), Status: status}
}

func (r Result) Encode() string {
	return r.Code + "," + strconv.FormatInt(r.Duration, 10) + "," + strconv.Itoa(r.Status)
}

// Decode only accepts codes for the expected hop. Never store an unknown
// header, arbitrary text or numbers outside the protocol's bounds.
func Decode(value, hop string) (Result, bool) {
	if len(value) > 80 {
		return Result{}, false
	}
	fields := strings.Split(value, ",")
	if len(fields) != 3 {
		return Result{}, false
	}
	code := fields[0]
	status, err := strconv.Atoi(fields[2])
	if err != nil || status != 0 && (status < 200 || status > 599) {
		return Result{}, false
	}
	duration, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || duration < 0 || duration > (3*time.Minute).Microseconds() {
		return Result{}, false
	}
	switch hop {
	case RelayHeader:
		switch code {
		case "ok", "route", "media", "busy", "body_read", "body_limit", "schema", "model_denied",
			"options", "tool_schema", "messages", "system_prompt", "history_limit", "internal":
			return Result{code, duration, status}, true
		}
	case OllamaTrailer:
		switch code {
		case "ok", "cancelled", "timeout", "connection_refused", "connection_reset", "connection_closed",
			"unreachable", "transport_error", "http_error", "not_found", "busy", "inference_error",
			"invalid_response", "incomplete_stream", "response_limit", "relay_write",
			"memory_limit", "runner_stopped", "tools_unsupported", "bad_request", "request_limit":
			return Result{code, duration, status}, true
		}
	}
	return Result{}, false
}

func TransportCode(err error) string {
	var timeout net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return "timeout"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused"
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		return "connection_reset"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "connection_closed"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return "unreachable"
	default:
		return "transport_error"
	}
}

func OllamaStatusCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusRequestEntityTooLarge:
		return "request_limit"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return "busy"
	case 499:
		return "cancelled"
	default:
		return "http_error"
	}
}
