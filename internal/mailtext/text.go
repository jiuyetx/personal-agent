// Package mailtext extracts bounded, inert text from a Gmail MIME tree.
// It never loads remote resources or attachment data.
package mailtext

import (
	"encoding/base64"
	"io"
	"mime"
	"strings"
	"unicode"

	"golang.org/x/net/html"
	gmail "google.golang.org/api/gmail/v1"
)

func Clean(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Map(func(c rune) rune {
		if unicode.IsControl(c) || unicode.Is(unicode.Cf, c) {
			return -1
		}
		return c
	}, s)
	runes := []rune(s)
	if len(runes) > n {
		return string(runes[:n]) + "…"
	}
	return s
}
func Header(m *gmail.Message, k string) string {
	if m.Payload != nil {
		for _, v := range m.Payload.Headers {
			if strings.EqualFold(v.Name, k) {
				if s, e := new(mime.WordDecoder).DecodeHeader(v.Value); e == nil {
					return s
				}
				return v.Value
			}
		}
	}
	return ""
}
func body(p *gmail.MessagePart, kind string, depth int) string {
	if p == nil || depth > 12 || p.Filename != "" {
		return ""
	}
	for _, v := range p.Headers {
		if strings.EqualFold(v.Name, "Content-Disposition") && strings.HasPrefix(strings.ToLower(v.Value), "attachment") {
			return ""
		}
	}
	if p.MimeType == kind && p.Body != nil && p.Body.AttachmentId == "" && len(p.Body.Data) <= 512<<10 {
		data, e := base64.RawURLEncoding.DecodeString(strings.TrimRight(p.Body.Data, "="))
		if e != nil {
			return ""
		}
		if kind == "text/plain" {
			return Clean(string(data), 5500)
		}
		z := html.NewTokenizer(strings.NewReader(string(data)))
		var b strings.Builder
		skip := false
		for {
			switch z.Next() {
			case html.ErrorToken:
				if z.Err() != io.EOF {
					return ""
				}
				return Clean(b.String(), 5500)
			case html.StartTagToken, html.EndTagToken:
				tag, _ := z.TagName()
				switch string(tag) {
				case "script", "style", "head":
					skip = !skip
				}
			case html.TextToken:
				if !skip {
					b.Write(z.Text())
					b.WriteByte(' ')
				}
			}
		}
	}
	for _, part := range p.Parts {
		if s := body(part, kind, depth+1); s != "" {
			return s
		}
	}
	return ""
}
func Text(m *gmail.Message) string {
	for _, t := range []string{"text/plain", "text/html"} {
		if s := body(m.Payload, t, 0); s != "" {
			return s
		}
	}
	return Clean(m.Snippet, 500)
}
