// Package sdk dispatches built-in plugins. External code runs only in an isolated runtime.
package sdk

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"sync/atomic"
	"time"
	"unicode/utf8"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

// Begin is only for a new user decision. The caller must durably save the key before returning.
func Begin(save func(string) error) (string, error) {
	if save == nil {
		return "", api.Invalid
	}
	var b [16]byte
	rand.Read(b[:])
	key := hex.EncodeToString(b[:])
	if err := save(key); err != nil {
		return "", api.Unavailable
	}
	return key, nil
}

type scoped struct {
	invocation         context.Context
	host               api.Host
	grant              func() api.Grant
	m                  api.Manifest
	requests, received atomic.Int64
}

func (h *scoped) bind(caller context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(h.invocation)
	propagate := func() { cancel(caller.Err()) }
	stop := context.AfterFunc(caller, propagate)
	if caller.Err() != nil {
		propagate()
	} else if clock, ok := h.host.(interface{ DeadlineExpired(context.Context) bool }); ok && clock.DeadlineExpired(caller) {
		// Replay can reach a virtual deadline before a wall timer, including before debiting a request.
		cancel(context.DeadlineExceeded)
	}
	if deadline, ok := caller.Deadline(); ok {
		if outer, exists := ctx.Deadline(); !exists || deadline.Before(outer) {
			limited, release := context.WithDeadline(ctx, deadline)
			return limited, func() { stop(); release(); cancel(nil) }
		}
	}
	return ctx, func() { stop(); cancel(nil) }
}

// A timer can deliver a host result before a concurrent deadline callback runs.
func contextFault(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		if context.Cause(ctx) == context.DeadlineExceeded {
			return api.Limit
		}
		return api.Public(err)
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= 0 {
		return api.Limit
	}
	return nil
}

func hostError(ctx context.Context, err error) error {
	var fault api.Fault
	if err != nil && (errors.As(err, &fault) || !errors.Is(err, context.Canceled)) {
		return api.Public(err)
	}
	if stopped := contextFault(ctx); stopped != nil {
		return stopped
	}
	return api.Public(err)
}

func (h *scoped) NowMS() int64 { return h.host.NowMS() }
func (h *scoped) Sleep(ctx context.Context, millis int64) error {
	if err := contextFault(h.invocation); err != nil {
		return err
	}
	if h.grant().Check(h.m) != nil || !slices.Contains(h.m.Permissions.Features, "sleep") {
		return api.Denied
	}
	if millis < 0 || millis > int64(h.m.Limits.Millis) {
		return api.Limit
	}
	ctx, done := h.bind(ctx)
	defer done()
	if err := contextFault(ctx); err != nil {
		return err
	}
	return hostError(ctx, h.host.Sleep(ctx, millis))
}

func (h *scoped) Fetch(ctx context.Context, r api.Fetch) (api.Response, error) {
	if err := contextFault(h.invocation); err != nil {
		return api.Response{}, err
	}
	p := h.m.Permissions
	if h.grant().Check(h.m) != nil || !p.Allows(r.URL, "http") || r.Session && !slices.Contains(p.Features, "session") {
		return api.Response{}, api.Denied
	}
	if r.Method != "GET" || len(r.Body) > 0 {
		return api.Response{}, api.Unsupported
	}
	ctx, done := h.bind(ctx)
	defer done()
	if err := contextFault(ctx); err != nil {
		return api.Response{}, err
	}
	if h.requests.Add(1) > int64(h.m.Limits.Requests) {
		return api.Response{}, api.Limit
	}
	out, err := h.host.Fetch(ctx, r)
	if err = hostError(ctx, err); err != nil {
		return api.Response{}, err
	}
	if h.grant().Check(h.m) != nil {
		return api.Response{}, api.Denied
	}
	if h.received.Add(int64(len(out.Body))) > int64(h.m.Limits.ResponseBytes) {
		return api.Response{}, api.Limit
	}
	if len(out.Location) > 8192 || !utf8.ValidString(out.Location) {
		return api.Response{}, api.Invalid
	}
	if err := contextFault(ctx); err != nil {
		return api.Response{}, err
	}
	return out, nil
}

func Execute(ctx context.Context, p api.Plugin, r api.Request, host api.Host, current func() api.Grant) (api.Result, error) {
	empty := api.Result{}
	if p == nil || host == nil || current == nil {
		return empty, api.Invalid
	}
	m := p.Manifest()
	if err := current().Request(m, r); err != nil {
		return empty, err
	}
	if r.Method == api.Authenticate || r.Method == api.RefreshSession {
		return empty, api.Unsupported
	}
	if err := contextFault(ctx); err != nil {
		return empty, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(m.Limits.Millis)*time.Millisecond)
	defer cancel()
	invocation, finish := context.WithCancel(ctx)
	out, err := p.Invoke(invocation, r, &scoped{invocation: invocation, host: host, grant: current, m: m})
	finish()
	if err != nil {
		return empty, api.Public(err)
	}
	if err := contextFault(ctx); err != nil {
		return empty, err
	}
	if out.API != api.Version {
		return empty, api.UnknownVersion
	}
	g := current()
	if err = g.Request(m, r); err != nil {
		return empty, err
	}
	if out.Plan != nil {
		if err = g.Plan(m, *out.Plan, time.UnixMilli(host.NowMS())); err != nil {
			return empty, err
		}
	}
	if out.URL != "" && !m.Permissions.Allows(out.URL, "") {
		return empty, api.Denied
	}
	if len(out.Links) > 0 && m.Kind != "crawler" {
		return empty, api.Denied
	}
	if len(out.Links) > 256 {
		return empty, api.Limit
	}
	for _, link := range out.Links {
		if !m.Permissions.Allows(link, "links") {
			return empty, api.Denied
		}
	}
	if out.Metadata != nil && !slices.Contains(m.Permissions.Features, "metadata") {
		return empty, api.Denied
	}
	if err := contextFault(ctx); err != nil {
		return empty, err
	}
	return out, nil
}
