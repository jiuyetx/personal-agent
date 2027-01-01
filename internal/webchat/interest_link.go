package webchat

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sync"
	"time"
)

const interestLinkConcurrency = 4

type interestExpectedHostKey struct{}
type interestLinkClientKey struct{}

// newInterestLinkClient creates a controlled HTTP client for public HTTPS link
// verification. Every dial resolves fresh DNS and connects directly to a
// verified public IP (preventing SSRF and DNS rebinding), disables proxies and
// redirects, and enforces per-link handshake/header timeouts. Call closeFn when
// the batch finishes to release idle connections.
func newInterestLinkClient() (*http.Client, func()) {
	tr := &http.Transport{
		Proxy:                 nil,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   interestLinkConcurrency,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   4 * time.Second,
		ResponseHeaderTimeout: 4 * time.Second,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			expectedHost, _ := ctx.Value(interestExpectedHostKey{}).(string)
			host, port, err := net.SplitHostPort(address)
			if err != nil || expectedHost == "" || host != expectedHost || port != "443" {
				return nil, errInterest
			}
			addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, errInterest
			}
			var dial net.Dialer
			for _, ip := range addresses {
				if !interestPublicIP(ip) {
					continue
				}
				conn, err := dial.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
				if err == nil {
					return conn, nil
				}
			}
			return nil, errInterest
		},
	}
	c := &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return c, tr.CloseIdleConnections
}

func withInterestLinkClient(ctx context.Context) (context.Context, func()) {
	c, closeFn := newInterestLinkClient()
	return context.WithValue(ctx, interestLinkClientKey{}, c), closeFn
}

// Resolve at connection time and reject local and special-use addresses. No
// proxy, cookies or redirects are used for user-supplied export links.
func interestPublicLink(ctx context.Context, raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Port() != "" {
		return false
	}
	reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	reqCtx = context.WithValue(reqCtx, interestExpectedHostKey{}, u.Hostname())
	c, _ := ctx.Value(interestLinkClientKey{}).(*http.Client)
	if c == nil {
		var closeFn func()
		c, closeFn = newInterestLinkClient()
		defer closeFn()
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodHead, raw, nil)
	if err != nil {
		return false
	}
	res, err := c.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	return res.StatusCode >= 200 && res.StatusCode < 300
}

// checkInterestLinksBatch checks a batch of links with bounded concurrency
// (up to interestLinkConcurrency) and returns results in the exact input order.
func checkInterestLinksBatch(ctx context.Context, links []string, check func(context.Context, string) bool) []bool {
	results := make([]bool, len(links))
	if check == nil || len(links) == 0 {
		return results
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, interestLinkConcurrency)
	for i, link := range links {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			continue
		}
		idx, target := i, link
		wg.Go(func() {
			defer func() {
				_ = recover()
				<-slots
			}()
			results[idx] = check(ctx, target)
		})
	}
	wg.Wait()
	return results
}

var interestReserved = func() []netip.Prefix {
	v4 := func(a, b, c, d byte, bits int) netip.Prefix {
		return netip.PrefixFrom(netip.AddrFrom4([4]byte{a, b, c, d}), bits).Masked()
	}
	prefixes := []netip.Prefix{
		v4(0, 0, 0, 0, 8), v4(100, 64, 0, 0, 10), v4(127, 0, 0, 0, 8),
		v4(169, 254, 0, 0, 16), v4(192, 0, 0, 0, 24), v4(192, 0, 2, 0, 24),
		v4(198, 18, 0, 0, 15), v4(198, 51, 100, 0, 24), v4(203, 0, 113, 0, 24),
		v4(224, 0, 0, 0, 4), v4(240, 0, 0, 0, 4),
	}
	for _, cidr := range []string{"2001:db8::/32", "2001::/23", "2002::/16", "64:ff9b::/96", "64:ff9b:1::/48", "fc00::/7", "fe80::/10"} {
		prefixes = append(prefixes, netip.MustParsePrefix(cidr))
	}
	return prefixes
}()

func interestPublicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
		return false
	}
	for _, p := range interestReserved {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}
