package wasmhost

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

var (
	ErrSchemeNotAllowed = errors.New("only https:// and wss:// schemes are allowed")
	ErrHostNotAllowed   = errors.New("host is not in manifest.net.allowed_hosts")
	ErrPrivateIPBlocked = errors.New("private, loopback, or link-local IP address is blocked")
)

// SecurityPolicy enforces manifest.net.allowed_hosts and blocks private/loopback IPs.
type SecurityPolicy struct {
	AllowedHosts          []string
	AllowLocalhostForTest bool
	resolver              *net.Resolver
}

// NewSecurityPolicy builds a SecurityPolicy from manifest allowed hosts.
func NewSecurityPolicy(allowedHosts []string, allowLocalhostForTest bool) *SecurityPolicy {
	normalized := make([]string, 0, len(allowedHosts))
	for _, h := range allowedHosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h != "" {
			normalized = append(normalized, h)
		}
	}
	return &SecurityPolicy{
		AllowedHosts:          normalized,
		AllowLocalhostForTest: allowLocalhostForTest,
		resolver:              net.DefaultResolver,
	}
}

// ValidateURL checks scheme, host allowlist, and literal IP safety.
func (p *SecurityPolicy) ValidateURL(rawURL string, isWS bool) (*url.URL, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if isWS {
		if scheme != "wss" && !(p.AllowLocalhostForTest && scheme == "ws") {
			return nil, fmt.Errorf("%w: got %q", ErrSchemeNotAllowed, u.Scheme)
		}
	} else {
		if scheme != "https" && !(p.AllowLocalhostForTest && scheme == "http") {
			return nil, fmt.Errorf("%w: got %q", ErrSchemeNotAllowed, u.Scheme)
		}
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return nil, errors.New("url missing host")
	}
	if !p.isHostAllowed(host) {
		return nil, fmt.Errorf("%w: %s", ErrHostNotAllowed, host)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if p.isBlockedAddr(addr) {
			return nil, fmt.Errorf("%w: %s", ErrPrivateIPBlocked, addr.String())
		}
	} else if !p.AllowLocalhostForTest && (host == "localhost" || strings.HasSuffix(host, ".localhost")) {
		return nil, fmt.Errorf("%w: %s", ErrPrivateIPBlocked, host)
	}
	return u, nil
}

func (p *SecurityPolicy) isHostAllowed(host string) bool {
	if len(p.AllowedHosts) == 0 {
		return false
	}
	for _, pat := range p.AllowedHosts {
		if pat == host {
			return true
		}
		if strings.HasPrefix(pat, "*.") {
			suffix := pat[1:] // ".example.com"
			if strings.HasSuffix(host, suffix) && len(host) > len(suffix) {
				return true
			}
		}
	}
	return false
}

func (p *SecurityPolicy) isBlockedAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if addr.IsLoopback() {
		return !p.AllowLocalhostForTest
	}
	if addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	// Explicitly block cloud metadata 169.254.169.254 (already link-local, defense in depth).
	if addr == netip.MustParseAddr("169.254.169.254") {
		return true
	}
	return false
}

// NewHTTPClient returns an http.Client with redirect and DialContext SSRF protections.
func (p *SecurityPolicy) NewHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			ips, err := p.resolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			var lastErr error
			for _, ip := range ips {
				if p.isBlockedAddr(ip) {
					lastErr = fmt.Errorf("%w: %s -> %s", ErrPrivateIPBlocked, host, ip.String())
					continue
				}
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			if lastErr == nil {
				lastErr = fmt.Errorf("no usable IP addresses for %s", host)
			}
			return nil, lastErr
		},
		TLSHandshakeTimeout: 10 * time.Second,
		MaxIdleConns:        16,
		IdleConnTimeout:     60 * time.Second,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("stopped after 5 redirects")
			}
			_, err := p.ValidateURL(req.URL.String(), false)
			return err
		},
	}
}
