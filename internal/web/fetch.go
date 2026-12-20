package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"
)

// DefaultMaxBytes is the per-request download cap FetchURL falls back to when
// the caller passes a non-positive budget. config.DefaultMaxFetchBytes is the
// user-facing settings default and mirrors this value; internal/web stays a
// stdlib-only leaf, so the two are pinned together by a test in internal/tools
// rather than by an import.
const DefaultMaxBytes = 250 * 1024

// ParsePrompt extracts all http/https URLs from a prompt text, matching
// the heuristic logic from gemini-cli.
func ParsePrompt(text string) (validUrls []string, errs []string) {
	tokens := strings.FieldsSeq(text)
	for token := range tokens {
		if strings.Contains(token, "://") {
			u, err := url.Parse(token)
			if err != nil {
				errs = append(errs, fmt.Sprintf("Malformed URL detected: %q.", token))
				continue
			}
			if u.Scheme == "http" || u.Scheme == "https" {
				validUrls = append(validUrls, u.String())
			} else {
				errs = append(errs, fmt.Sprintf("Unsupported protocol in URL: %q. Only http and https are supported.", token))
			}
		}
	}
	return
}

// NormalizeURL strips trailing slashes, downcases hostnames, and removes default ports.
func NormalizeURL(u string) string {
	parsed, err := url.Parse(u)
	if err != nil {
		return u
	}
	parsed.Host = strings.ToLower(parsed.Host)
	if strings.HasSuffix(parsed.Path, "/") && len(parsed.Path) > 1 {
		parsed.Path = strings.TrimSuffix(parsed.Path, "/")
	}
	if (parsed.Scheme == "http" && parsed.Port() == "80") ||
		(parsed.Scheme == "https" && parsed.Port() == "443") {
		host := parsed.Hostname()
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		parsed.Host = host
	}
	return parsed.String()
}

// GitHubBlobToRaw converts github.com/.../blob/... URLs to raw.githubusercontent.com
func GitHubBlobToRaw(u string) string {
	parsed, err := url.Parse(u)
	if err != nil {
		return u
	}
	if parsed.Hostname() == "github.com" {
		parts := strings.Split(parsed.Path, "/")
		// parts: "", "owner", "repo", "blob", "branch", "path..."
		if len(parts) >= 5 && parts[3] == "blob" {
			parsed.Host = "raw.githubusercontent.com"
			newParts := append(parts[:3], parts[4:]...)
			parsed.Path = strings.Join(newParts, "/")
			return parsed.String()
		}
	}
	return u
}

type hostRateLimiter struct {
	mu    sync.Mutex
	hosts map[string][]time.Time
}

var globalRateLimiter = &hostRateLimiter{
	hosts: make(map[string][]time.Time),
}

// Allow limits to 10 requests per minute per host
func (r *hostRateLimiter) Allow(host string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-time.Minute)

	var valid []time.Time
	for _, t := range r.hosts[host] {
		if t.After(cutoff) {
			valid = append(valid, t)
		}
	}

	if len(valid) >= 10 {
		return fmt.Errorf("rate limit exceeded for host %s (10 requests per minute)", host)
	}

	valid = append(valid, now)
	r.hosts[host] = valid
	return nil
}

// IsPrivateHost returns true if a hostname resolves to a private IP or loopback.
func IsPrivateHost(host string) bool {
	hostname := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		hostname = h
	}

	if hostname == "localhost" {
		return true
	}

	ips, err := net.LookupIP(hostname)
	if err != nil {
		// If DNS lookup fails, block to be safe against SSRF
		return true
	}

	for _, ip := range ips {
		if isPrivateIP(ip) {
			return true
		}
	}
	return false
}

var (
	// cgnatPrefix covers RFC 6598 Shared Address Space (CGNAT / Tailscale).
	cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")
	// thisNetPrefix covers RFC 1122 "this network" addresses (0.0.0.0/8).
	thisNetPrefix = netip.MustParsePrefix("0.0.0.0/8")
	// ietfProtoPrefix covers RFC 6890 IETF protocol assignments (192.0.0.0/24).
	ietfProtoPrefix = netip.MustParsePrefix("192.0.0.0/24")
	// benchmarkPrefix covers RFC 2544 IANA benchmark testing addresses.
	benchmarkPrefix = netip.MustParsePrefix("198.18.0.0/15")
	// reservedIPv4Prefix covers RFC 1112 reserved Class E + 255.255.255.255 broadcast (240.0.0.0/4).
	reservedIPv4Prefix = netip.MustParsePrefix("240.0.0.0/4")
	// ipv4CompatV6Prefix covers deprecated RFC 4291 §2.5.5.1 IPv4-compatible IPv6 (::/96).
	ipv4CompatV6Prefix = netip.MustParsePrefix("::/96")
	// nat64WellKnownPrefix covers RFC 6052 well-known IPv4/IPv6 translation (64:ff9b::/96).
	nat64WellKnownPrefix = netip.MustParsePrefix("64:ff9b::/96")
	// nat64LocalPrefix covers RFC 8215 local-use IPv4/IPv6 translation (64:ff9b:1::/48).
	nat64LocalPrefix = netip.MustParsePrefix("64:ff9b:1::/48")
	// sixToFourPrefix covers deprecated RFC 3056 / RFC 7526 6to4 addresses (2002::/16).
	sixToFourPrefix = netip.MustParsePrefix("2002::/16")
	// siteLocalV6Prefix covers deprecated RFC 3879 IPv6 site-local addresses (fec0::/10).
	siteLocalV6Prefix = netip.MustParsePrefix("fec0::/10")
)

func isPrivateIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() {
		return true
	}
	return cgnatPrefix.Contains(addr) ||
		thisNetPrefix.Contains(addr) ||
		ietfProtoPrefix.Contains(addr) ||
		benchmarkPrefix.Contains(addr) ||
		reservedIPv4Prefix.Contains(addr) ||
		ipv4CompatV6Prefix.Contains(addr) ||
		nat64WellKnownPrefix.Contains(addr) ||
		nat64LocalPrefix.Contains(addr) ||
		sixToFourPrefix.Contains(addr) ||
		siteLocalV6Prefix.Contains(addr)
}

// errPrivateIPBlocked is returned by safeDialContext when a target hostname or
// resolved IP falls in a private, loopback, link-local, or reserved range.
// FetchURL treats it as a permanent SSRF rejection and skips retry backoff.
var errPrivateIPBlocked = errors.New("access to private IP blocked")

func safeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}

	if strings.EqualFold(host, "localhost") {
		return nil, fmt.Errorf("%w: %s", errPrivateIPBlocked, addr)
	}

	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}

	var safeIP net.IP
	for _, ip := range ips {
		if isPrivateIP(ip) {
			return nil, fmt.Errorf("%w: %s resolves to %s", errPrivateIPBlocked, host, ip.String())
		}
		if safeIP == nil {
			safeIP = ip
		}
	}

	if safeIP == nil {
		return nil, fmt.Errorf("no valid IP for host %s", host)
	}

	d := net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	// Connect directly to the resolved safe IP to prevent DNS rebinding
	return d.DialContext(ctx, network, net.JoinHostPort(safeIP.String(), port))
}

func newSafeTransport() *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	// Disable ambient HTTP(S)_PROXY so net/http always dials the target host
	// through safeDialContext rather than tunneling unchecked private/metadata
	// targets through an external proxy (or failing when a local proxy sits on
	// 127.0.0.1 / RFC1918).
	tr.Proxy = nil
	tr.DialContext = safeDialContext
	return tr
}

var safeHTTPClient = &http.Client{
	Timeout:   10 * time.Second,
	Transport: newSafeTransport(),
}

// FetchURL fetches a URL using the safe client, enforcing SSRF rules, rate limits,
// and a max bytes cap. It retries 5xx and 429 up to 3 times.
//
// A non-positive maxBytes falls back to DefaultMaxBytes rather than capping the
// body at zero, so a caller that forgets to thread its configured budget gets a
// sane download instead of silently-empty content.
func FetchURL(ctx context.Context, u string, maxBytes int) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	parsed, err := url.Parse(u)
	if err != nil {
		return nil, err
	}

	if err := globalRateLimiter.Allow(parsed.Hostname()); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "SagittariusBot/1.0 (+https://github.com/undeadindustries/sagittarius)")

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(1<<attempt) * time.Second):
			}
		}

		resp, err := safeHTTPClient.Do(req)
		if err != nil {
			if errors.Is(err, errPrivateIPBlocked) || ctx.Err() != nil {
				return nil, err
			}
			lastErr = err
			continue
		}

		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("http %d", resp.StatusCode)
			_ = resp.Body.Close()
			continue
		}

		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("http %d: %s", resp.StatusCode, resp.Status)
		}

		return readCapped(resp.Body, maxBytes)
	}
	return nil, fmt.Errorf("fetch failed after 3 attempts: %v", lastErr)
}

// readCapped reads at most maxBytes from r, truncating anything beyond it. A
// non-positive maxBytes means DefaultMaxBytes; it never means "read nothing".
func readCapped(r io.Reader, maxBytes int) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	// One byte past the cap distinguishes "exactly at the cap" from "truncated".
	data, err := io.ReadAll(io.LimitReader(r, int64(maxBytes)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBytes {
		return data[:maxBytes], nil
	}
	return data, nil
}

// HTMLToText is a simple heuristic text extractor that preserves basic links.
func HTMLToText(htmlBytes []byte, baseURL string) string {
	doc, err := html.Parse(bytes.NewReader(htmlBytes))
	if err != nil {
		// fallback to raw
		return string(htmlBytes)
	}

	var buf bytes.Buffer
	var f func(*html.Node)
	f = func(n *html.Node) {
		if n.Type == html.ElementNode {
			if n.Data == "script" || n.Data == "style" || n.Data == "head" || n.Data == "noscript" || n.Data == "svg" {
				return
			}
			if n.Data == "a" {
				// extract text and append href
				var href string
				for _, a := range n.Attr {
					if a.Key == "href" {
						href = a.Val
						break
					}
				}

				var innerText bytes.Buffer
				var extractText func(*html.Node)
				extractText = func(cn *html.Node) {
					if cn.Type == html.TextNode {
						innerText.WriteString(strings.TrimSpace(cn.Data))
						innerText.WriteString(" ")
					}
					for c := cn.FirstChild; c != nil; c = c.NextSibling {
						extractText(c)
					}
				}
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					extractText(c)
				}

				text := strings.TrimSpace(innerText.String())
				if text != "" && href != "" {
					fmt.Fprintf(&buf, "%s (%s) ", text, href)
				} else if text != "" {
					buf.WriteString(text + " ")
				} else if href != "" {
					buf.WriteString(href + " ")
				}
				return // Don't recurse normally, we already handled inner text
			}
		}
		if n.Type == html.TextNode {
			text := strings.TrimSpace(n.Data)
			if text != "" {
				buf.WriteString(text)
				buf.WriteString(" ")
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			f(c)
		}
	}
	f(doc)

	// Clean up extra spaces
	return strings.Join(strings.Fields(buf.String()), " ")
}
