package network

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"sync/atomic"
	"testing"
)

func TestPin(t *testing.T) {
	for _, addr := range []string{"169.254.169.254", "100.100.100.200", "0.0.0.0", "192.0.2.10", "10.2.4.1", "168.63.129.16", "::ffff:127.0.0.1", "::1", "fc00::3", "64:ff9b::7f00:1", "2002:7f00:1::", "2001:db8::1", "fe80::1"} {
		if public(netip.MustParseAddr(addr)) {
			t.Fatal(addr)
		}
	}
	n := 0
	var dialed string
	tr := &transport{lookup: func(context.Context, string, string) ([]netip.Addr, error) {
		n++
		a := []netip.Addr{netip.MustParseAddr("93.184.216.34")}
		if n > 1 {
			a = append(a, netip.MustParseAddr("127.0.0.1"))
		}
		return a, nil
	}, dial: func(_ context.Context, _, addr string) (net.Conn, error) {
		dialed = addr
		return nil, errors.New("fixture")
	}}
	_, _ = tr.dialContext(t.Context(), "tcp", "example.org:443")
	if dialed != "93.184.216.34:443" || n != 1 {
		t.Fatal("did not dial validated address")
	}
	dialed = ""
	_, err := tr.dialContext(t.Context(), "tcp", "example.org:443")
	if !errors.Is(err, ErrDenied) || dialed != "" {
		t.Fatal("mixed answer accepted")
	}
}

func TestRedirectPolicy(t *testing.T) {
	second := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("crossed origins") }))
	defer second.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, second.URL, 302) }))
	defer first.Close()
	for _, p := range []Policy{{}, {FixtureOrigin: first.URL}, {Origins: []string{}}} {
		c := Client(p)
		defer c.CloseIdleConnections()
		if _, err := c.Get(first.URL); !errors.Is(err, ErrDenied) {
			t.Fatalf("unexpected redirect error %v", err)
		}
	}
	a, _ := http.NewRequest("GET", "https://a.example/", nil)
	b, _ := http.NewRequest("GET", "https://b.example/", nil)
	for _, k := range []string{"Authorization", "Cookie", "X-Key", "Referer", "Range"} {
		b.Header.Set(k, "fixture")
	}
	if err := Client(Policy{}).CheckRedirect(b, []*http.Request{a}); err != nil || len(b.Header) != 1 || b.Header.Get("Range") == "" {
		t.Fatal("redirect leaked headers")
	}
	for _, raw := range []string{"ftp://a.example", "http://u:p@host", "http://example.org:0/", "http://[::1%25eth0]/", "https://a.example./"} {
		if _, err := Parse(raw); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestAuthorizedSingleSend(t *testing.T) {
	var requests, checks atomic.Int32
	var revoked atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.WriteHeader(204)
			return
		}
		revoked.Store(true)
		panic(http.ErrAbortHandler)
	}))
	defer srv.Close()
	c := Client(Policy{FixtureOrigin: srv.URL, Reauthorize: func(*url.URL) bool { checks.Add(1); return !revoked.Load() }})
	defer c.CloseIdleConnections()
	res, err := c.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if _, err := c.Get(srv.URL); err == nil {
		t.Fatal("closed connection succeeded")
	}
	if checks.Load() != 4 || requests.Load() != 2 {
		t.Fatalf("%d requests after %d authorizations", requests.Load(), checks.Load())
	}
	if _, err := c.Get(srv.URL); !errors.Is(err, ErrDenied) || checks.Load() != 5 || requests.Load() != 2 {
		t.Fatal("lost revocation", err)
	}
}

func TestRevokedDuringTLS(t *testing.T) {
	var revoked, sent atomic.Bool
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sent.Store(true) }))
	srv.TLS = &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		revoked.Store(true)
		return nil, nil
	}}
	srv.StartTLS()
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	c := Client(Policy{FixtureOrigin: srv.URL, FixtureRoots: roots, Reauthorize: func(*url.URL) bool { return !revoked.Load() }})
	defer c.CloseIdleConnections()
	res, err := c.Get(srv.URL)
	if res != nil {
		res.Body.Close()
	}
	if !errors.Is(err, ErrDenied) || !revoked.Load() || sent.Load() {
		t.Fatal("revoked during handshake", err)
	}
}
