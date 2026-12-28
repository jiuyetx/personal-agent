package webchat

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"golang.org/x/net/html"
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
	return workflowArtifact{Title: title, Source: target, Text: content}, err
}

var workflowBrowser = client(8 * time.Second)

func extractWorkflowPage(body io.Reader) (string, string, error) {
	const limit = 2 << 20
	raw, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil || len(raw) > limit {
		return "", "", errors.New("invalid page")
	}
	page, err := html.Parse(strings.NewReader(string(raw)))
	if err != nil {
		return "", "", err
	}
	var title, content string
	for n := range page.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		switch n.Data {
		case "title":
			title = clipRunes(pageText(n, 300), 160)
		case "main", "article":
			if content == "" {
				content = clipRunes(pageText(n, 12000), 3500)
			}
		}
		if title != "" && content != "" {
			break
		}
	}
	if content == "" {
		return "", "", errors.New("page has no readable main content")
	}
	if title == "" {
		title = "公开网页"
	}
	return title, content, nil
}

func pageText(root *html.Node, limit int) string {
	var b strings.Builder
	var extract func(*html.Node)
	extract = func(n *html.Node) {
		if b.Len() >= limit {
			return
		}
		switch n.Data {
		case "script", "style", "noscript", "nav", "form", "iframe", "template", "svg":
			if n.Type == html.ElementNode {
				return
			}
		}
		if n.Type == html.TextNode {
			b.WriteString(strings.Join(strings.Fields(n.Data), " "))
			b.WriteByte(' ')
		}
		for c := n.FirstChild; c != nil && b.Len() < limit; c = c.NextSibling {
			extract(c)
		}
	}
	extract(root)
	return strings.TrimSpace(b.String())
}
