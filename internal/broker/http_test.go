package broker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/geekjapan/JD-2J/internal/network"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/pkg/sdk"
	"github.com/geekjapan/JD-2J/plugins/examples"
	"github.com/geekjapan/JD-2J/runtime/dsl"
)

type fixtures map[string]*http.Client

func (s fixtures) RoundTrip(r *http.Request) (*http.Response, error) {
	c := s[network.Origin(r.URL)]
	if c == nil {
		return nil, network.ErrDenied
	}
	return c.Transport.RoundTrip(r)
}
func client(t *testing.T, origins ...string) fixtures {
	f := fixtures{}
	for _, origin := range origins {
		c := network.Client(network.Policy{FixtureOrigin: origin, Reauthorize: func(*url.URL) bool { return true }})
		t.Cleanup(c.CloseIdleConnections)
		f[origin] = c
	}
	return f
}

func grant(m api.Manifest) func() api.Grant {
	return func() api.Grant {
		return api.Grant{Pinned: m.Digest(), User: m.Permissions, System: m.Permissions, Limits: m.Limits}
	}
}

func TestStatusWithoutBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("wrong method")
		}
		w.Header().Set("Content-Length", "2097152")
		if r.URL.Path == "/start" {
			w.Header().Set("Location", "/end")
			w.Header().Set("Set-Cookie", "test=sent; Path=/")
			w.WriteHeader(302)
		} else if r.Header.Get("Cookie") != "test=sent" {
			t.Error("cookie not forwarded")
		}
		_, _ = w.Write([]byte{0xff})
	}))
	defer srv.Close()
	m := examples.Crawler{Origin: srv.URL}.Manifest()
	m.Permissions.Features = []string{"http", "session"}
	m.Limits.Requests, m.Limits.ResponseBytes = 3, 128
	h, c := newHost(m, grant(m))
	defer c.CloseIdleConnections()
	h.transport = client(t, srv.URL)
	req := api.Fetch{Method: "GET", URL: srv.URL + "/start", Session: true, Follow: true, SkipBody: true}
	got, err := h.Fetch(t.Context(), req)
	if err != nil || got.Status != 200 || got.Body != nil || h.limits.Requests != 1 {
		t.Fatalf("status, session, or request accounting failed: %+v %v", got, err)
	}
	req.SkipBody = false
	if _, err := h.Fetch(t.Context(), req); err != api.Limit {
		t.Fatal("ordinary GET bypassed byte limit", err)
	}
}

func TestSessionScope(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	var first, second *httptest.Server
	record := func(r *http.Request, expected string) {
		if r.Header.Get("Cookie") != expected || r.Referer() != "" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected credential, session or referrer")
		}
		mu.Lock()
		calls = append(calls, r.URL.Path)
		mu.Unlock()
	}
	second = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r, "")
		w.Header().Add("Set-Cookie", "marker=second; Path=/")
		fmt.Fprint(w, "done")
	}))
	defer second.Close()
	first = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			record(r, "")
			w.Header().Add("Set-Cookie", "marker=first; Path=/")
			w.Header().Set("Location", "/next")
			w.WriteHeader(302)
			fmt.Fprint(w, "step")
		case "/next":
			record(r, "marker=first")
			w.Header().Set("Location", second.URL+"/end")
			w.WriteHeader(307)
		case "/check":
			record(r, "marker=first")
		case "/plain":
			record(r, "")
		default:
			t.Error("unexpected path")
		}
	}))
	defer first.Close()
	m := examples.Crawler{Origin: first.URL}.Manifest()
	m.Permissions = api.Permissions{Origins: []string{first.URL, second.URL}, Features: []string{"http", "session"}}
	slices.Sort(m.Permissions.Origins)
	m.Limits.Requests = 5
	f := client(t, first.URL, second.URL)
	get := func(h *host, path string, session, follow bool) (api.Response, error) {
		return h.Fetch(t.Context(), api.Fetch{Method: "GET", URL: first.URL + path, Session: session, Follow: follow})
	}
	// Each invocation gets a new jar even for the same origin, plugin and user.
	for range 2 {
		h, _ := newHost(m, grant(m))
		h.transport = f
		res, err := get(h, "/start", true, true)
		if err != nil || res.Status != 200 || string(res.Body) != "done" {
			t.Fatal(err)
		}
		if _, err := get(h, "/check", true, false); err != nil {
			t.Fatal(err)
		}
		if _, err := get(h, "/plain", false, false); err != nil {
			t.Fatal(err)
		}
		if _, err := get(h, "/start", true, false); err != api.Limit {
			t.Fatal(err)
		}
	}
	want := []string{"/start", "/next", "/end", "/check", "/plain"}
	mu.Lock()
	if !slices.Equal(calls, append(want, want...)) {
		t.Error(calls)
	}
	mu.Unlock()
	m.Limits.Requests = 1
	h, _ := newHost(m, grant(m))
	h.transport = f
	if res, err := get(h, "/start", true, false); err != nil || res.Status != 302 || res.Location != "/next" {
		t.Fatal(err)
	}
	h, _ = newHost(m, grant(m))
	h.transport = f
	if _, err := get(h, "/start", true, true); err != api.Limit {
		t.Fatal("redirect ignored request budget", err)
	}
	m.Limits.Requests = 3
	m.Limits.ResponseBytes = 7
	h, _ = newHost(m, grant(m))
	h.transport = f
	if _, err := get(h, "/start", true, true); err != api.Limit {
		t.Fatal("redirect ignored cumulative response budget", err)
	}
	m.Limits.ResponseBytes = 4096
	m.Permissions.Origins = []string{first.URL}
	h, _ = newHost(m, grant(m))
	h.transport = f
	if _, err := get(h, "/start", true, true); err != api.Denied {
		t.Fatal("ungranted origin", err)
	}
}

func TestBrokerDenials(t *testing.T) {
	var revoked atomic.Bool
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/revoke":
			revoked.Store(true)
			w.Header().Set("Location", "/forbidden")
			w.WriteHeader(302)
		case "/wait":
			<-r.Context().Done()
		case "/huge":
			w.(http.Flusher).Flush()
			fmt.Fprint(w, strings.Repeat("a", 5000))
		case "/cookie":
			w.Header().Add("Set-Cookie", "id="+strings.Repeat("b", 800))
		case "/cycle":
			w.Header().Set("Location", "/cycle")
			w.WriteHeader(303)
		case "/duplicate":
			w.Header().Add("Location", "/next")
			w.Header().Add("Location", "/next")
			w.WriteHeader(302)
		default:
			t.Error("forbidden request")
		}
	}))
	defer endpoint.Close()
	m := examples.Hoster{Origin: endpoint.URL}.Manifest()
	m.Permissions.Features = []string{"http", "session"}
	m.Limits.Requests = 20
	m.Limits.MemoryBytes = 600
	m.Limits.ResponseBytes = 500
	current := func() api.Grant {
		if revoked.Load() {
			return api.Grant{}
		}
		return grant(m)()
	}
	h, c := newHost(m, current)
	defer c.CloseIdleConnections()
	request := api.Fetch{Method: "GET", URL: endpoint.URL + "/forbidden", Session: true, Follow: true}
	if _, err := h.Fetch(t.Context(), request); err != api.Denied {
		t.Fatal("default loopback policy", err)
	}
	f := client(t, endpoint.URL)
	for _, tc := range []struct {
		path string
		err  error
	}{
		{"/wait", context.DeadlineExceeded}, {"/huge", api.Limit}, {"/cookie", api.Limit}, {"/cycle", api.Limit}, {"/duplicate", api.Invalid}, {"/revoke", api.Denied},
	} {
		h, _ := newHost(m, current)
		h.transport = f
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		request.URL = endpoint.URL + tc.path
		res, err := h.Fetch(ctx, request)
		cancel()
		if !errors.Is(err, tc.err) || !reflect.DeepEqual(res, api.Response{}) {
			t.Fatalf("%s: %v", tc.path, err)
		}
	}
}

func TestDSLThroughBroker(t *testing.T) {
	var calls atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) > 2 || r.URL.Path != "/item/a" || len(r.Cookies()) != 0 {
			t.Error("invalid request")
		}
		w.Header().Set("X-Budget", strings.Repeat("x", 1900))
		fmt.Fprint(w, `<a data-item='{"name":"example.bin"}' href='/file/a'>Item</a>`)
	}))
	defer endpoint.Close()
	data, err := os.ReadFile("../../plugins/examples/session.yaml")
	if err != nil {
		t.Fatal(err)
	}
	program, err := dsl.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	program.Manifest.Pattern = regexp.QuoteMeta(endpoint.URL) + "/item/[a-z]+"
	program.Manifest.Permissions.Origins = []string{endpoint.URL}
	data, err = dsl.Encode(program)
	if err != nil {
		t.Fatal(err)
	}
	p, err := dsl.Load(data)
	if err != nil {
		t.Fatal(err)
	}
	m := p.Manifest()
	req := api.Request{API: api.Version, Method: api.CrawlLinks, URL: endpoint.URL + "/item/a"}
	h, _ := newHost(m, grant(m))
	h.transport = client(t, endpoint.URL)
	out, err := sdk.Execute(h.memory.Bind(t.Context()), p, req, h, grant(m))
	if err != nil || out.Plan == nil || out.Plan.URL != endpoint.URL+"/file/a" || out.Plan.Name != "example.bin" || !slices.Equal(out.Links, []string{out.Plan.URL}) {
		t.Fatal(out, err)
	}
	if _, err := Execute(t.Context(), p, req, grant(m)); err != api.Denied || calls.Load() != 1 {
		t.Fatal("unrestricted access", err)
	}
	program.Manifest.Limits.MemoryBytes = 2500
	data, err = dsl.Encode(program)
	if err != nil {
		t.Fatal(err)
	}
	p, err = dsl.Load(data)
	if err != nil {
		t.Fatal(err)
	}
	m = p.Manifest()
	h, _ = newHost(m, grant(m))
	h.transport = client(t, endpoint.URL)
	out, err = sdk.Execute(h.memory.Bind(t.Context()), p, req, h, grant(m))
	if err != api.Limit || calls.Load() != 2 || !reflect.DeepEqual(out, api.Result{}) {
		t.Fatal("separate broker and interpreter limits", err)
	}
}

func TestBudgetAfterFailure(t *testing.T) {
	var calls atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/duplicate":
			w.Header().Add("Location", "/one")
			w.Header().Add("Location", "/two")
		case "/partial":
			w.Header().Set("Content-Length", "4")
		case "/overflow":
			w.(http.Flusher).Flush()
			fmt.Fprint(w, "more")
		case "/next":
			fmt.Fprint(w, "ab")
			return
		}
		fmt.Fprint(w, "abc")
	}))
	defer endpoint.Close()
	m := examples.Hoster{Origin: endpoint.URL}.Manifest()
	m.Permissions.Features = []string{"http"}
	m.Limits.Requests = 3
	m.Limits.ResponseBytes = 4
	for path, want := range map[string]error{"/partial": api.Unavailable, "/duplicate": api.Invalid, "/overflow": api.Limit} {
		calls.Store(0)
		h, _ := newHost(m, grant(m))
		h.transport = client(t, endpoint.URL)
		req := api.Fetch{Method: "GET", URL: endpoint.URL + path}
		if _, err := h.Fetch(t.Context(), req); err != want {
			t.Fatal(path, err)
		}
		if h.limits.ResponseBytes > 1 {
			t.Error("body was not charged", path)
		}
		req.URL = endpoint.URL + "/next"
		if _, err := h.Fetch(t.Context(), req); err != api.Limit {
			t.Error("budget reset", path, err)
		}
		if path == "/overflow" && calls.Load() != 1 {
			t.Error("limit did not stop the next request")
		}
	}
}
