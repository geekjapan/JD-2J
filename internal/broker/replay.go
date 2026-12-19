package broker

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/geekjapan/JD-2J/internal/network"
	"github.com/geekjapan/JD-2J/internal/observation"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

// Exchange is a synthetic fixture. No request is dispatched to a remote endpoint.
type Exchange struct {
	URL       string `json:"url"`
	Cookie    string `json:"cookie"`
	SetCookie string `json:"set_cookie"`
	Code      int    `json:"code"`
	Location  string `json:"location"`
	WaitMS    int64  `json:"wait_ms,omitempty"`
	Failure   string `json:"failure,omitempty"`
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
	script Replay
	events [][3]any
	waited bool
	guard  sync.Mutex
}

func (h *playback) NowMS() int64 {
	h.guard.Lock()
	defer h.guard.Unlock()
	return h.script.Clock
}

func (h *playback) Sleep(ctx context.Context, ms int64) error {
	h.guard.Lock()
	defer h.guard.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	i := len(h.events)
	if h.waited || i >= len(h.script.Steps) || ms <= 0 || ms != h.script.Steps[i].WaitMS {
		h.mismatch = "requests"
		return api.Denied
	}
	h.waited = true
	h.script.Clock += ms
	return nil
}

func (h *playback) Fetch(ctx context.Context, f api.Fetch) (api.Response, error) {
	h.guard.Lock()
	defer h.guard.Unlock()
	previous := len(h.events)
	out, err := h.host.Fetch(ctx, f)
	if err == api.Unavailable && len(h.events) > previous && h.script.Steps[len(h.events)-1].Failure == "timeout" {
		return api.Response{}, api.Limit
	}
	return out, err
}

func (h *playback) RoundTrip(req *http.Request) (*http.Response, error) {
	i := len(h.events)
	if i >= len(h.script.Steps) || req.Method != "GET" || req.URL.String() != h.script.Steps[i].URL {
		h.mismatch = "requests"
		return nil, network.ErrDenied
	}
	step := h.script.Steps[i]
	if (step.WaitMS > 0) != h.waited {
		h.mismatch = "requests"
		return nil, network.ErrDenied
	}
	h.waited = false
	if req.Header.Get("Cookie") != step.Cookie {
		h.mismatch = "cookie"
		return nil, network.ErrDenied
	}
	h.events = append(h.events, [3]any{req.Method, req.URL.RequestURI(), step.Cookie != ""})
	if step.Failure != "" {
		return nil, network.ErrUnavailable
	}
	header := make(http.Header)
	if step.SetCookie != "" {
		header.Set("Set-Cookie", step.SetCookie)
	}
	if step.Location != "" {
		header.Set("Location", step.Location)
	}
	return &http.Response{StatusCode: step.Code, Header: header, Body: io.NopCloser(strings.NewReader(""))}, nil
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
	h.transport = h
	report, err := observation.Run(h.memory.Bind(ctx), p, r, h, current, in)
	h.guard.Lock()
	defer h.guard.Unlock()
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
