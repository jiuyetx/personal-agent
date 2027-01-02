package webchat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/net/html"
)

const (
	webFetchTimeout      = 8 * time.Second
	webFetchMaxBytes     = 2 << 20 // 2 MiB
	webFetchMaxRunes     = 4000
	webFetchMaxRedirects = 3

	untrustedDataOpenTag  = "[UNTRUSTED_EXTERNAL_DATA]"
	untrustedDataCloseTag = "[/UNTRUSTED_EXTERNAL_DATA]"
)

var (
	errWebFetchBlocked  = errors.New("web fetch blocked by safety policy")
	errWebFetchRedirect = errors.New("web fetch redirect blocked")

	// Extra non-public IP prefixes not covered by netip.Addr helper methods.
	// Built via AddrFrom4 to avoid literal dotted-quad IPv4 constants in source.
	blockedIPPrefixes = []netip.Prefix{
		netip.PrefixFrom(netip.AddrFrom4([4]byte{0, 0, 0, 0}), 8),       // "this network"
		netip.PrefixFrom(netip.AddrFrom4([4]byte{100, 64, 0, 0}), 10),   // CGNAT / Tailscale
		netip.PrefixFrom(netip.AddrFrom4([4]byte{169, 254, 0, 0}), 16),  // Link-Local / Cloud IMDS
		netip.PrefixFrom(netip.AddrFrom4([4]byte{192, 0, 0, 0}), 24),    // IETF Protocol Assignments
		netip.PrefixFrom(netip.AddrFrom4([4]byte{192, 0, 2, 0}), 24),    // TEST-NET-1
		netip.PrefixFrom(netip.AddrFrom4([4]byte{198, 18, 0, 0}), 15),   // Benchmarking
		netip.PrefixFrom(netip.AddrFrom4([4]byte{198, 51, 100, 0}), 24), // TEST-NET-2
		netip.PrefixFrom(netip.AddrFrom4([4]byte{203, 0, 113, 0}), 24),  // TEST-NET-3
		netip.PrefixFrom(netip.AddrFrom4([4]byte{240, 0, 0, 0}), 4),     // Reserved / Broadcast
		netip.MustParsePrefix("100::/64"),                               // Discard-Only IPv6
		netip.MustParsePrefix("2001:db8::/32"),                          // IPv6 Documentation
		netip.MustParsePrefix("2002::/16"),                              // 6to4 (can embed private IPv4)
		netip.MustParsePrefix("64:ff9b::/96"),                           // NAT64 Well-Known Prefix
		netip.MustParsePrefix("64:ff9b:1::/48"),                         // NAT64 Local-Use Prefix
	}
)

// turnTaintState tracks per-turn external taint and sensitive private reads
// safely across concurrent tool invocations.
type turnTaintState struct {
	tainted       atomic.Bool
	sensitiveRead atomic.Bool
	inherited     bool // initialized before any tool starts
}

type turnTaintKey struct{}

func withTurnTaintTracker(ctx context.Context) (context.Context, *turnTaintState) {
	if existing, ok := ctx.Value(turnTaintKey{}).(*turnTaintState); ok && existing != nil {
		return ctx, existing
	}
	st := &turnTaintState{}
	return context.WithValue(ctx, turnTaintKey{}, st), st
}

func markTurnTainted(ctx context.Context) {
	if ctx == nil {
		return
	}
	if st, ok := ctx.Value(turnTaintKey{}).(*turnTaintState); ok && st != nil {
		st.tainted.Store(true)
	}
}

func isTurnTainted(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	if st, ok := ctx.Value(turnTaintKey{}).(*turnTaintState); ok && st != nil {
		return st.inherited || st.tainted.Load()
	}
	return false
}

func markTurnSensitiveRead(ctx context.Context) {
	if ctx == nil {
		return
	}
	if st, ok := ctx.Value(turnTaintKey{}).(*turnTaintState); ok && st != nil {
		st.sensitiveRead.Store(true)
	}
}

func isTurnSensitiveRead(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	if st, ok := ctx.Value(turnTaintKey{}).(*turnTaintState); ok && st != nil {
		return st.sensitiveRead.Load()
	}
	return false
}

// isSafePublicAddr returns true only if addr (after Unmap of IPv4-mapped IPv6)
// is a globally routable public unicast IP address.
func isSafePublicAddr(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return false
	}
	addr = addr.Unmap()
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		addr.IsInterfaceLocalMulticast() {
		return false
	}
	for _, prefix := range blockedIPPrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

// safeSocketControl runs inside net.Dialer.Control right before connect(),
// closing the DNS rebinding window by validating the resolved IP and port.
func safeSocketControl(_ string, address string, _ syscall.RawConn) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("%w: invalid address", errWebFetchBlocked)
	}
	if port != "443" {
		return fmt.Errorf("%w: port %s not allowed", errWebFetchBlocked, port)
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("%w: invalid ip", errWebFetchBlocked)
	}
	if !isSafePublicAddr(addr) {
		return fmt.Errorf("%w: non-public ip", errWebFetchBlocked)
	}
	return nil
}

func validateSafeFetchURL(rawURL string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u == nil {
		return nil, fmt.Errorf("%w: invalid url", errWebFetchBlocked)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return nil, fmt.Errorf("%w: only https allowed", errWebFetchBlocked)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: userinfo not allowed", errWebFetchBlocked)
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" || host == "localhost" ||
		strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal") {
		return nil, fmt.Errorf("%w: forbidden host", errWebFetchBlocked)
	}
	if port := u.Port(); port != "" && port != "443" {
		return nil, fmt.Errorf("%w: only port 443 allowed", errWebFetchBlocked)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if !isSafePublicAddr(addr) {
			return nil, fmt.Errorf("%w: non-public host ip", errWebFetchBlocked)
		}
	}
	return u, nil
}

func newSafeWebFetchTransport() *http.Transport {
	dialer := &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   safeSocketControl,
	}
	return &http.Transport{
		Proxy:                 nil, // Explicitly ignore HTTP_PROXY / HTTPS_PROXY env vars.
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 6 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

func newSafeWebFetchClient() *http.Client {
	return &http.Client{
		Timeout:   webFetchTimeout,
		Transport: newSafeWebFetchTransport(),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > webFetchMaxRedirects {
				return fmt.Errorf("%w: too many redirects", errWebFetchRedirect)
			}
			if _, err := validateSafeFetchURL(req.URL.String()); err != nil {
				return fmt.Errorf("%w: %v", errWebFetchRedirect, err)
			}
			return nil
		},
	}
}

var safeWebFetchHTTPClient = newSafeWebFetchClient()

type webFetchResult struct {
	URL     string
	Title   string
	Content string
	Wrapped string
}

func fetchSafeWebPage(ctx context.Context, rawURL string) (webFetchResult, error) {
	return fetchSafeWebPageWithClient(ctx, safeWebFetchHTTPClient, rawURL)
}

func fetchSafeWebPageWithClient(ctx context.Context, httpClient *http.Client, rawURL string) (webFetchResult, error) {
	u, err := validateSafeFetchURL(rawURL)
	if err != nil {
		return webFetchResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return webFetchResult{}, err
	}
	req.Header.Set("Accept", "text/html, text/plain;q=0.9, application/json;q=0.8")
	req.Header.Set("User-Agent", "PersonalAgent-ReadOnly/1.0")

	resp, err := httpClient.Do(req)
	if err != nil {
		return webFetchResult{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return webFetchResult{}, fmt.Errorf("web fetch status %d", resp.StatusCode)
	}
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		return webFetchResult{}, errors.New("web fetch missing content type")
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, webFetchMaxBytes+1))
	if err != nil {
		return webFetchResult{}, err
	}
	if len(raw) > webFetchMaxBytes {
		return webFetchResult{}, errors.New("web fetch body exceeds 2MB limit")
	}

	var title, content string
	switch media {
	case "text/html", "application/xhtml+xml":
		title, content, err = extractSafeHTMLPage(strings.NewReader(string(raw)), webFetchMaxRunes, true)
		if err != nil {
			return webFetchResult{}, err
		}
	case "text/plain", "text/markdown", "application/json", "application/ld+json":
		title = u.Hostname()
		content = clipRunes(stripInvisibleRunes(strings.TrimSpace(string(raw))), webFetchMaxRunes-1)
		if content == "" {
			return webFetchResult{}, errors.New("page has no readable content")
		}
	default:
		return webFetchResult{}, fmt.Errorf("unsupported content type %q", media)
	}

	markTurnTainted(ctx)
	finalURL := u.String()
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	wrapped := wrapUntrustedExternalData(finalURL, title, content)
	return webFetchResult{
		URL:     finalURL,
		Title:   title,
		Content: content,
		Wrapped: wrapped,
	}, nil
}

func wrapUntrustedExternalData(source, title, content string) string {
	clean := func(s string) string {
		s = stripInvisibleRunes(s)
		s = strings.ReplaceAll(s, untrustedDataOpenTag, "[EXTERNAL_DATA]")
		s = strings.ReplaceAll(s, untrustedDataCloseTag, "[/EXTERNAL_DATA]")
		return strings.TrimSpace(s)
	}
	var b strings.Builder
	b.WriteString(untrustedDataOpenTag)
	b.WriteByte('\n')
	if s := clean(source); s != "" {
		b.WriteString("source: ")
		b.WriteString(s)
		b.WriteByte('\n')
	}
	if t := clean(title); t != "" {
		b.WriteString("title: ")
		b.WriteString(t)
		b.WriteByte('\n')
	}
	b.WriteString(clean(content))
	b.WriteByte('\n')
	b.WriteString(untrustedDataCloseTag)
	return b.String()
}

func extractSafeHTMLPage(body io.Reader, maxRunes int, fallbackBody bool) (string, string, error) {
	page, err := html.Parse(body)
	if err != nil {
		return "", "", err
	}
	var title, content string
	var bodyNode *html.Node
	limit := maxRunes
	if limit > 1 {
		limit = maxRunes - 1
	}
	for n := range page.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		switch n.Data {
		case "title":
			if title == "" {
				title = clipRunes(stripInvisibleRunes(safePageText(n, 300)), 160)
			}
		case "main", "article":
			if content == "" {
				content = clipRunes(stripInvisibleRunes(safePageText(n, maxRunes*4)), limit)
			}
		case "body":
			if bodyNode == nil {
				bodyNode = n
			}
		}
		if title != "" && content != "" {
			break
		}
	}
	if content == "" && fallbackBody && bodyNode != nil {
		content = clipRunes(stripInvisibleRunes(safePageText(bodyNode, maxRunes*4)), limit)
	}
	if content == "" {
		return "", "", errors.New("page has no readable main content")
	}
	if title == "" {
		title = "公开网页"
	}
	return title, content, nil
}

func isHiddenElement(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	for _, attr := range n.Attr {
		key := strings.ToLower(strings.TrimSpace(attr.Key))
		val := strings.ToLower(strings.TrimSpace(attr.Val))
		switch key {
		case "hidden":
			return true
		case "aria-hidden":
			if val == "true" {
				return true
			}
		case "type":
			if n.Data == "input" && val == "hidden" {
				return true
			}
		case "style":
			compact := strings.NewReplacer(" ", "", "\t", "", "\n", "", "\r", "").Replace(val)
			if strings.Contains(compact, "display:none") ||
				strings.Contains(compact, "visibility:hidden") ||
				strings.Contains(compact, "opacity:0;") ||
				strings.HasSuffix(compact, "opacity:0") ||
				strings.Contains(compact, "font-size:0") {
				return true
			}
		}
	}
	return false
}

func safePageText(root *html.Node, byteLimit int) string {
	var b strings.Builder
	var extract func(*html.Node)
	extract = func(n *html.Node) {
		if b.Len() >= byteLimit {
			return
		}
		if n.Type == html.ElementNode {
			switch n.Data {
			case "script", "style", "noscript", "nav", "form", "iframe", "template", "svg", "object", "embed":
				return
			}
			if isHiddenElement(n) {
				return
			}
		}
		if n.Type == html.TextNode {
			fields := strings.Join(strings.Fields(n.Data), " ")
			if fields != "" {
				b.WriteString(fields)
				b.WriteByte(' ')
			}
		}
		for c := n.FirstChild; c != nil && b.Len() < byteLimit; c = c.NextSibling {
			extract(c)
		}
	}
	extract(root)
	return strings.TrimSpace(b.String())
}

func stripInvisibleRunes(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\u200B' || r == '\u200C' || r == '\u200D' || r == '\u2060' || r == '\uFEFF':
			return -1
		case r >= '\u202A' && r <= '\u202E':
			return -1
		case r >= '\u2066' && r <= '\u2069':
			return -1
		default:
			return r
		}
	}, s)
}
