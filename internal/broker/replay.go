package broker

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/geekjapan/JD-2J/internal/network"
	"github.com/geekjapan/JD-2J/internal/observation"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

// Exchange is a synthetic fixture. No request is dispatched to a remote endpoint.
type Exchange struct {
	URL         string `json:"url"`
	Cookie      string `json:"cookie"`
	SetCookie   string `json:"set_cookie"`
	Code        int    `json:"code"`
	Body        string `json:"body,omitempty"`
	Location    string `json:"location"`
	HeaderBytes int    `json:"header_bytes,omitempty"`
	WaitMS      int64  `json:"wait_ms,omitempty"`
	Failure     string `json:"failure,omitempty"`
}

type Replay struct {
	Clock int64      `json:"clock_ms"`
	Steps []Exchange `json:"steps"`
}

type Observation struct {
	observation.Report
	Requests [][3]any `json:"requests"`
	Cookie   bool     `json:"cookie"`
}

// Mismatch identifies a difference in a replay without exposing either request.
type Mismatch string

func (m Mismatch) Error() string { return "different_" + string(m) }

type playback struct {
	mismatch Mismatch
	*host
	script   Replay
	events   [][3]any
	waited   int64
	elapsed  int64
	deadline time.Time
	callers  map[time.Time]int64
	guard    sync.Mutex
}

func (h *playback) NowMS() int64 {
	h.guard.Lock()
	defer h.guard.Unlock()
	return h.script.Clock
}

func (h *playback) expired() bool {
	return time.Until(h.deadline) <= time.Duration(h.elapsed)*time.Millisecond
}

// A shorter absolute deadline starts its virtual budget on first use, even across split waits.
func (h *playback) callerExpired(ctx context.Context, ms int64) bool {
	limit, ok := ctx.Deadline()
	if !ok || !limit.Before(h.deadline) {
		return false
	}
	if h.callers == nil {
		h.callers = make(map[time.Time]int64)
	}
	key := limit.UTC()
	start, seen := h.callers[key]
	if !seen {
		if len(h.callers) >= 64 {
			return true
		}
		start = h.elapsed
		h.callers[key] = start
	}
	if start < 0 || time.Until(limit) <= time.Duration(h.elapsed-start+ms)*time.Millisecond {
		h.callers[key] = -1
		return true
	}
	return false
}

func (h *playback) DeadlineExpired(ctx context.Context) bool {
	h.guard.Lock()
	defer h.guard.Unlock()
	return h.expired() || h.callerExpired(ctx, 0)
}

func (h *playback) Sleep(ctx context.Context, ms int64) error {
	h.guard.Lock()
	defer h.guard.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if h.expired() || h.callerExpired(ctx, ms) {
		return api.Limit
	}
	if ms == 0 {
		return nil
	}
	i := len(h.events)
	if i >= len(h.script.Steps) || ms < 0 || ms > h.script.Steps[i].WaitMS-h.waited {
		h.mismatch = "requests"
		return api.Denied
	}
	h.elapsed += ms
	if h.expired() {
		return api.Limit
	}
	h.waited += ms
	h.script.Clock += ms
	return nil
}

func (h *playback) Fetch(ctx context.Context, f api.Fetch) (api.Response, error) {
	if !h.guard.TryLock() {
		return api.Response{}, api.Unavailable
	}
	defer h.guard.Unlock()
	if h.expired() || h.callerExpired(ctx, 0) {
		return api.Response{}, api.Limit
	}
	return h.host.Fetch(ctx, f)
}

func (h *playback) RoundTrip(req *http.Request) (*http.Response, error) {
	i := len(h.events)
	if i >= len(h.script.Steps) || req.Method != "GET" {
		h.mismatch = "requests"
		return nil, network.ErrDenied
	}
	step := h.script.Steps[i]
	expected, err := network.Parse(step.URL)
	if err != nil || expected.String() != req.URL.String() || step.WaitMS != h.waited {
		h.mismatch = "requests"
		return nil, network.ErrDenied
	}
	h.waited = 0
	if req.Header.Get("Cookie") != step.Cookie {
		h.mismatch = "cookie"
		return nil, network.ErrDenied
	}
	h.events = append(h.events, [3]any{req.Method, req.URL.RequestURI(), step.Cookie != ""})
	if step.Failure == "timeout" {
		return nil, context.DeadlineExceeded
	}
	if step.Failure == "connection" {
		return nil, network.ErrUnavailable
	}
	header := step.header()
	// The live broker charges the remaining header bytes and rejects an exhausted budget.
	if extra := step.HeaderBytes - headerBytes(header); extra > 0 {
		h.memory.Charge(extra)
	}
	return &http.Response{StatusCode: step.Code, Header: header, Body: io.NopCloser(strings.NewReader(step.Body)), ContentLength: int64(len(step.Body))}, nil
}

// Inspect grants only an isolated replay. Its transport has no network fallback.
func Inspect(ctx context.Context, p api.Plugin, r api.Request, in observation.Input, script Replay) (Observation, error) {
	var empty Observation
	if p == nil || !script.valid() {
		return empty, api.Invalid
	}
	m := p.Manifest()
	current := func() api.Grant {
		return api.Grant{Pinned: m.Digest(), User: m.Permissions, System: m.Permissions, Limits: m.Limits}
	}
	base, c := newHost(m, current)
	defer c.CloseIdleConnections()
	h := &playback{host: base, script: script, events: make([][3]any, 0, len(script.Steps))}
	h.deadline = time.Now().Add(time.Duration(m.Limits.Millis) * time.Millisecond)
	if d, ok := ctx.Deadline(); ok && d.Before(h.deadline) {
		h.deadline = d
	}
	h.transport = h
	report, err := observation.Run(h.memory.Bind(ctx), p, r, h, current, in)
	h.guard.Lock()
	defer h.guard.Unlock()
	if ctx.Err() != nil {
		return empty, api.Public(ctx.Err())
	}
	if h.elapsed != 0 && h.expired() {
		return empty, api.Limit
	}
	if h.mismatch != "" {
		return empty, h.mismatch
	}
	if len(h.events) != len(script.Steps) && (err == nil || len(h.events) > 0 && h.script.Steps[len(h.events)-1].Failure != "") {
		return empty, Mismatch("requests")
	}
	if err != nil {
		return empty, err
	}
	out := Observation{Report: report, Requests: h.events}
	u, err := network.Parse(r.URL)
	if err != nil {
		return empty, api.Invalid
	}
	if jar := h.sessions[network.Origin(u)]; jar != nil {
		for _, cookie := range jar.Cookies(u) {
			for _, step := range script.Steps {
				if cookie.String() == strings.SplitN(step.SetCookie, ";", 2)[0] {
					out.Cookie = true
				}
			}
		}
	}
	return out, nil
}
