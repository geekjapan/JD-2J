// Package network owns outbound connections. Plugins supply URLs, never transports.
package network

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

var ErrDenied = errors.New("network policy denied request")
var ErrUnavailable = errors.New("connection failed")

type Policy struct {
	// Origins is nil for user-directed public transfers. An empty list grants nothing.
	Origins []string
	// Confirmed binds a direct transfer to the effective origin the user approved.
	Confirmed      *url.URL
	FixtureOrigin  string
	MaxConnections int
	FixtureRoots   *x509.CertPool
	Reauthorize    func(*url.URL) bool
}

func Parse(raw string) (*url.URL, error) {
	if len(raw) > 8192 {
		return nil, ErrDenied
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" ||
		strings.ContainsAny(u.Host, "%\\") || strings.HasSuffix(u.Host, ":") || strings.HasSuffix(u.Hostname(), ".") {
		return nil, ErrDenied
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return nil, ErrDenied
		}
	}
	for _, r := range u.Host {
		if r > 127 || r < 33 {
			return nil, ErrDenied
		}
	}
	return u, nil
}

func Origin(u *url.URL) string { return u.Scheme + "://" + strings.ToLower(u.Host) }

func effectivePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return strings.TrimLeft(port, "0")
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func (p Policy) Check(u *url.URL) error {
	if u == nil {
		return ErrDenied
	}
	v, err := Parse(u.String())
	if err != nil || v.Host != u.Host || v.Scheme != u.Scheme || u.Opaque != "" {
		return ErrDenied
	}
	if c := p.Confirmed; c != nil && (c.Scheme != u.Scheme || !strings.EqualFold(c.Hostname(), u.Hostname()) || effectivePort(c) != effectivePort(u)) {
		return ErrDenied
	}
	origin := Origin(u)
	if p.Origins != nil && !slices.Contains(p.Origins, origin) || p.Reauthorize != nil && !p.Reauthorize(u) {
		return ErrDenied
	}
	if p.FixtureOrigin != "" {
		if p.FixtureOrigin != origin || !literalLoopback(u.Hostname()) {
			return ErrDenied
		}
	} else if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !public(ip) {
		return ErrDenied
	}
	return nil
}

func literalLoopback(host string) bool { return host == "127.0.0.1" || host == "::1" }

var reserved = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "168.63.129.16/32", "2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20"} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

func public(ip netip.Addr) bool {
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" || ip.Is4In6() {
		return false
	}
	if ip.Is6() && ip.As16()[0]&0xe0 != 0x20 {
		return false
	}
	for _, prefix := range reserved {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

type transport struct {
	policy Policy
	base   *http.Transport
	lookup func(context.Context, string, string) ([]netip.Addr, error)
	dial   func(context.Context, string, string) (net.Conn, error)
}

func (t *transport) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, ErrDenied
	}
	if t.policy.FixtureOrigin != "" && literalLoopback(host) {
		return t.dial(ctx, network, address)
	}
	ips, err := t.lookup(ctx, "ip", host)
	if err != nil {
		return nil, ErrUnavailable
	}
	if len(ips) == 0 {
		return nil, ErrDenied
	}
	for i, ip := range ips {
		// LookupNetIP can expose IPv4 DNS results in IPv4-mapped form.
		ips[i] = ip.Unmap()
		if !public(ips[i]) {
			return nil, ErrDenied
		}
	}
	for _, ip := range ips {
		conn, err := t.dial(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, ErrUnavailable
}

// Each authorized request has a dedicated connection. Check again after DNS and while TLS is negotiating.
type requestTarget struct{}
type authorizedConn struct {
	net.Conn
	check func() bool
}

func (c authorizedConn) Write(b []byte) (int, error) {
	if !c.check() {
		return 0, ErrDenied
	}
	return c.Conn.Write(b)
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Host != "" && req.Host != req.URL.Host {
		return nil, ErrDenied
	}
	if err := t.policy.Check(req.URL); err != nil {
		return nil, err
	}
	if t.policy.Reauthorize != nil {
		req = req.WithContext(context.WithValue(req.Context(), requestTarget{}, *req.URL))
	}
	return t.base.RoundTrip(req)
}
func (t *transport) CloseIdleConnections() { t.base.CloseIdleConnections() }

func Client(p Policy) *http.Client {
	if p.MaxConnections < 1 {
		p.MaxConnections = 4
	}
	t := &transport{policy: p, lookup: net.DefaultResolver.LookupNetIP, dial: (&net.Dialer{Timeout: 10 * time.Second}).DialContext}
	t.base = &http.Transport{DialContext: t.dialContext, DisableCompression: true, ForceAttemptHTTP2: true,
		TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 20 * time.Second, IdleConnTimeout: 30 * time.Second,
		MaxConnsPerHost: p.MaxConnections, MaxResponseHeaderBytes: 1 << 20}
	// An internal transport retry would bypass the request budget and current grant.
	if p.Reauthorize != nil {
		t.base.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			target, ok := ctx.Value(requestTarget{}).(url.URL)
			if !ok {
				return nil, ErrDenied
			}
			conn, err := t.dialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return authorizedConn{conn, func() bool { return p.Reauthorize(&target) }}, nil
		}
		t.base.DisableKeepAlives = true
		t.base.ForceAttemptHTTP2 = false
		t.base.Protocols = new(http.Protocols)
		t.base.Protocols.SetHTTP1(true)
	}
	if p.FixtureOrigin != "" && p.FixtureRoots != nil {
		t.base.TLSClientConfig = &tls.Config{RootCAs: p.FixtureRoots, MinVersion: tls.VersionTLS12}
	}
	return &http.Client{Transport: t, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 8 {
			return ErrDenied
		}
		last := via[len(via)-1]
		if last.URL.Scheme == "https" && req.URL.Scheme != "https" {
			return ErrDenied
		}
		if last.Method != http.MethodGet && last.Method != http.MethodHead {
			return ErrDenied
		}
		req.Header.Del("Referer")
		if slices.ContainsFunc(via, func(old *http.Request) bool { return Origin(old.URL) != Origin(req.URL) }) {
			keep := http.Header{}
			for _, k := range []string{"Range", "If-Range", "Accept-Encoding"} {
				if v := req.Header.Get(k); v != "" {
					keep.Set(k, v)
				}
			}
			req.Header = keep
		}
		return p.Check(req.URL)
	}}
}
