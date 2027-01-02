package webchat

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
)

// These operator-owned routes are the pilot's complete navigation allowlist.
var workflowPages = map[string]string{
	"go-releases": "https://go.dev/doc/devel/release",
	"go-security": "https://go.dev/doc/security/",
}

func readWorkflowPage(ctx context.Context, key string) (workflowArtifact, error) {
	target, ok := workflowPages[key]
	if !ok {
		return workflowArtifact{}, errInvalid
	}
	if _, err := validateSafeFetchURL(target); err != nil {
		return workflowArtifact{}, errInvalid
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return workflowArtifact{}, err
	}
	req.Header.Set("Accept", "text/html")
	response, err := workflowBrowser.Do(req)
	if err != nil {
		return workflowArtifact{}, err
	}
	defer response.Body.Close()
	media, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if response.StatusCode != 200 || err != nil || media != "text/html" {
		return workflowArtifact{}, errors.New("page unavailable")
	}
	title, content, err := extractWorkflowPage(response.Body)
	if err != nil {
		return workflowArtifact{}, err
	}
	markTurnTainted(ctx)
	return workflowArtifact{Title: title, Source: target, Text: content}, nil
}

var workflowBrowser = &http.Client{
	Timeout:   webFetchTimeout,
	Transport: newSafeWebFetchTransport(),
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func extractWorkflowPage(body io.Reader) (string, string, error) {
	raw, err := io.ReadAll(io.LimitReader(body, webFetchMaxBytes+1))
	if err != nil || len(raw) > webFetchMaxBytes {
		return "", "", errors.New("invalid page")
	}
	return extractSafeHTMLPage(strings.NewReader(string(raw)), 3500, false)
}
