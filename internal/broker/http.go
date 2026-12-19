// Package broker runs one plugin invocation with fresh, origin-bound HTTP sessions.
package broker

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/geekjapan/JD-2J/internal/network"
	"github.com/geekjapan/JD-2J/internal/quota"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/pkg/sdk"
)

type host struct {
	mu        sync.Mutex
	transport http.RoundTripper
	allowed   func(*url.URL) bool
	sessions  map[string]*cookiejar.Jar
	limits    api.Limits
	memory    *quota.Memory
}

// Dispatch authorizes and executes exactly one installed variant, including on ambiguous failures.
func Dispatch(ctx context.Context, variants []api.Plugin, preferred string, r api.Request, current func(string) api.Grant) (api.Result, sdk.Selection, error) {
	p, choice, err := sdk.Select(variants, preferred)
	if err != nil {
		return api.Result{}, choice, err
	}
	if current == nil {
		return api.Result{}, choice, api.Invalid
	}
	out, err := Execute(ctx, p, r, func() api.Grant { return current(choice.Runtime) })
	return out, choice, err
}

func Execute(ctx context.Context, p api.Plugin, r api.Request, grant func() api.Grant) (api.Result, error) {
	if p == nil || grant == nil {
		return api.Result{}, api.Invalid
	}
	h, client := newHost(p.Manifest(), grant)
	defer client.CloseIdleConnections()
	return sdk.Execute(h.memory.Bind(ctx), p, r, h, grant)
}

func newHost(m api.Manifest, grant func() api.Grant) (*host, *http.Client) {
	allowed := func(u *url.URL) bool { return grant().Check(m) == nil && m.Permissions.Allows(u.String(), "http") }
	c := network.Client(network.Policy{Origins: m.Permissions.Origins, Reauthorize: allowed, MaxConnections: 1})
	return &host{transport: c.Transport, allowed: allowed, sessions: map[string]*cookiejar.Jar{}, limits: m.Limits, memory: quota.New(m.Limits.MemoryBytes)}, c
}

func (*host) NowMS() int64 { return time.Now().UnixMilli() }
func (*host) Sleep(ctx context.Context, ms int64) error {
	timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (h *host) Fetch(ctx context.Context, f api.Fetch) (api.Response, error) {
	var empty api.Response
	if f.Method != "GET" || len(f.Body) != 0 {
		return empty, api.Unsupported
	}
	if !h.mu.TryLock() {
		return empty, api.Unavailable
	}
	defer h.mu.Unlock()
	u, err := network.Parse(f.URL)
	if err != nil {
		return empty, api.Denied
	}
	for hops := 0; ; hops++ {
		if ctx.Err() != nil {
			return empty, ctx.Err()
		}
		if hops > 8 || h.limits.Requests <= 0 {
			return empty, api.Limit
		}
		if !h.allowed(u) {
			return empty, api.Denied
		}
		h.limits.Requests--
		res, err := h.get(ctx, u, f.Session)
		if err == api.Limit {
			h.limits.Requests = 0
		}
		if ctx.Err() != nil {
			return empty, ctx.Err()
		}
		if err != nil {
			return empty, err
		}
		if !f.Follow || res.Location == "" || !slices.Contains([]int{301, 302, 303, 307, 308}, res.Status) {
			return res, nil
		}
		next, err := u.Parse(res.Location)
		if err != nil || u.Scheme == "https" && next.Scheme != "https" {
			return empty, api.Denied
		}
		u = next
	}
}

func (h *host) get(ctx context.Context, u *url.URL, session bool) (api.Response, error) {
	var empty api.Response
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return empty, api.Denied
	}
	var jar *cookiejar.Jar
	if session {
		key := network.Origin(u)
		jar = h.sessions[key]
		if jar == nil {
			jar, _ = cookiejar.New(nil)
			h.sessions[key] = jar
		}
		for _, c := range jar.Cookies(u) {
			req.AddCookie(c)
		}
	}
	res, err := h.transport.RoundTrip(req)
	if err != nil {
		if errors.Is(err, network.ErrDenied) {
			return empty, api.Denied
		}
		return empty, api.Unavailable
	}
	defer res.Body.Close()
	// Limit all retained response data, including intermediate redirect cookies.
	for key, values := range res.Header {
		for _, value := range values {
			if !h.memory.Charge(len(key) + len(value) + 4) {
				return empty, api.Limit
			}
		}
	}
	n := min(h.memory.Left(), h.limits.ResponseBytes)
	if n < 0 || res.ContentLength > int64(n) {
		return empty, api.Limit
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, int64(n)+1))
	h.limits.ResponseBytes -= len(body)
	if !h.memory.Charge(len(body)) || len(body) > n {
		return empty, api.Limit
	}
	if err != nil {
		return empty, api.Unavailable
	}
	loc := res.Header.Get("Location")
	if len(loc) > 8192 || !utf8.ValidString(loc) || len(res.Header.Values("Location")) > 1 {
		return empty, api.Invalid
	}
	if session {
		jar.SetCookies(u, res.Cookies())
	}
	return api.Response{Status: res.StatusCode, Body: body, Location: loc}, nil
}
