package sdk_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/pkg/sdk"
	"github.com/geekjapan/JD-2J/plugins/examples"
)

const origin = "https://files.example"

type fixture struct{}

func (fixture) NowMS() int64                       { return 1735689600000 }
func (fixture) Sleep(context.Context, int64) error { panic("unexpected sleep") }
func (fixture) Fetch(context.Context, api.Fetch) (api.Response, error) {
	panic("unexpected network access")
}

func grant(m api.Manifest) func() api.Grant {
	return func() api.Grant {
		return api.Grant{Pinned: m.Digest(), User: m.Permissions, System: m.Permissions, Limits: m.Limits}
	}
}

func TestSharedSDK(t *testing.T) {
	var plans []*api.Plan
	for _, p := range []api.Plugin{examples.Hoster{Origin: origin}, examples.Crawler{Origin: origin}} {
		m := p.Manifest()
		input := api.Request{API: api.Version, Method: m.Methods[0], URL: origin + "/item/alpha"}
		result, err := sdk.Execute(t.Context(), p, input, fixture{}, grant(m))
		if err != nil || result.Plan == nil || result.Plan.URL != origin+"/file/alpha" {
			t.Fatal(err)
		}
		if m.Kind == "crawler" && !reflect.DeepEqual(result.Links, []string{result.Plan.URL}) {
			t.Fatal("missing link")
		}
		plans = append(plans, result.Plan)
		input.Method = api.Authenticate
		if _, err = sdk.Execute(t.Context(), p, input, fixture{}, grant(m)); !errors.Is(err, api.Unsupported) {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(plans[0], plans[1]) {
		t.Fatal("different plans")
	}
}

type bad struct {
	examples.Hoster
	leak bool
}

func (p bad) Invoke(ctx context.Context, r api.Request, h api.Host) (api.Result, error) {
	if p.leak {
		return api.Result{API: api.Version, URL: "hidden"}, errors.New("credential=hidden")
	}
	_, err := h.Fetch(ctx, api.Fetch{URL: r.URL, Method: "GET"})
	return api.Result{API: api.Version, Status: "hidden"}, err
}

func TestDeniedResultsAreEmpty(t *testing.T) {
	for _, leak := range []bool{true, false} {
		p := bad{examples.Hoster{Origin: origin}, leak}
		r := api.Request{API: api.Version, Method: api.PrepareDownload, URL: origin + "/item/a"}
		out, err := sdk.Execute(t.Context(), p, r, fixture{}, grant(p.Manifest()))
		if err == nil || strings.Contains(err.Error(), "hidden") || !reflect.DeepEqual(out, api.Result{}) {
			t.Fatalf("unsafe error or returned data")
		}
	}
	if key, err := sdk.Begin(func(string) error { return errors.New("credential=hidden") }); err != api.Unavailable || key != "" {
		t.Fatal("ticket released without persistence")
	}
}

type retained struct {
	examples.Hoster
	host api.Host
}

func (p *retained) Manifest() api.Manifest {
	m := p.Hoster.Manifest()
	m.Permissions.Features = []string{"http", "sleep"}
	return m
}

func (p *retained) Invoke(_ context.Context, r api.Request, h api.Host) (api.Result, error) {
	p.host = h
	return api.Result{API: api.Version}, h.Sleep(context.Background(), 1)
}

type clock struct {
	fixture
	calls int
}

func (c *clock) Sleep(ctx context.Context, _ int64) error {
	c.calls++
	if _, ok := ctx.Deadline(); !ok {
		return api.Invalid
	}
	return ctx.Err()
}

type expired struct{ *retained }

func (p expired) Invoke(parent context.Context, r api.Request, h api.Host) (api.Result, error) {
	ctx, cancel := context.WithTimeout(parent, 0)
	defer cancel()
	if err := h.Sleep(ctx, 1); err != api.Limit {
		return api.Result{}, err
	}
	_, err := h.Fetch(ctx, api.Fetch{Method: "GET", URL: r.URL})
	return api.Result{}, err
}

type interruptedHost struct {
	fixture
	stop  context.CancelFunc
	fault error
}

func (h interruptedHost) Sleep(context.Context, int64) error { h.stop(); return h.fault }
func (h interruptedHost) Fetch(context.Context, api.Fetch) (api.Response, error) {
	h.stop()
	return api.Response{}, h.fault
}

type interruptedCall struct {
	*retained
	fetch bool
}

func (p interruptedCall) Invoke(ctx context.Context, r api.Request, h api.Host) (api.Result, error) {
	var err error
	if p.fetch {
		_, err = h.Fetch(ctx, api.Fetch{Method: "GET", URL: r.URL})
	} else {
		err = h.Sleep(ctx, 1)
	}
	if err == nil {
		return api.Result{}, api.Invalid
	}
	return api.Result{}, err
}

func TestInterruptedFault(t *testing.T) {
	r := api.Request{API: api.Version, Method: api.PrepareDownload, URL: origin + "/item/a"}
	for _, fetch := range []bool{true, false} {
		for _, fault := range []api.Fault{api.Reconcile, api.RetryUnsafe, api.Denied} {
			p := interruptedCall{&retained{Hoster: examples.Hoster{Origin: origin}}, fetch}
			ctx, cancel := context.WithCancel(t.Context())
			got, err := sdk.Execute(ctx, p, r, interruptedHost{stop: cancel, fault: fault}, grant(p.Manifest()))
			cancel()
			if !reflect.DeepEqual(got, api.Result{}) || err != fault {
				t.Fatalf("fetch=%v err=%v want=%v", fetch, err, fault)
			}
		}
	}
}

// Model a timer whose cancellation callback has not run yet.
type pendingDeadline struct {
	context.Context
	at time.Time
}

func (c pendingDeadline) Deadline() (time.Time, bool) { return c.at, true }

func TestDeadlineBeforeNotification(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := api.Request{API: api.Version, Method: api.PrepareDownload, URL: origin + "/item/a"}
		for _, fetch := range []bool{false, true} {
			p := interruptedCall{&retained{Hoster: examples.Hoster{Origin: origin}}, fetch}
			ctx := pendingDeadline{t.Context(), time.Now().Add(100 * time.Millisecond)}
			calls := 0
			host := interruptedHost{stop: func() {
				calls++
				time.Sleep(100 * time.Millisecond)
			}}
			for i := 0; i < 2; i++ {
				_, err := sdk.Execute(ctx, p, r, host, grant(p.Manifest()))
				if err != api.Limit || calls != 1 {
					t.Errorf("fetch=%v attempt=%d calls=%d err=%v", fetch, i, calls, err)
				}
			}
		}
	})
}

func TestHostDeadline(t *testing.T) {
	p := expired{&retained{Hoster: examples.Hoster{Origin: origin}}}
	r := api.Request{API: api.Version, Method: api.PrepareDownload, URL: origin + "/item/a"}
	if _, err := sdk.Execute(t.Context(), p, r, fixture{}, grant(p.Manifest())); err != api.Limit {
		t.Fatal(err)
	}
}

func TestHostLifetime(t *testing.T) {
	p := &retained{Hoster: examples.Hoster{Origin: origin}}
	r := api.Request{API: api.Version, Method: api.PrepareDownload, URL: origin + "/item/a"}
	c := &clock{}
	checked := false
	current := func() api.Grant {
		if c.calls == 1 && !checked {
			checked = true
			if err := p.host.Sleep(context.Background(), 1); err != api.Cancelled {
				t.Fatal("retained privilege during result checks", err)
			}
		}
		return grant(p.Manifest())()
	}
	if _, err := sdk.Execute(t.Context(), p, r, c, current); err != nil {
		t.Fatal(err)
	}
	if _, err := p.host.Fetch(context.Background(), api.Fetch{Method: "GET", URL: r.URL}); err != api.Cancelled {
		t.Fatal(err)
	}
	if err := p.host.Sleep(context.Background(), 1); err != api.Cancelled || c.calls != 1 || !checked {
		t.Fatal(err, c.calls)
	}
}

type hostWithLinks struct{ examples.Hoster }

func (p hostWithLinks) Manifest() api.Manifest {
	m := p.Hoster.Manifest()
	m.Permissions.Features = []string{"download", "links"}
	return m
}
func (p hostWithLinks) Invoke(_ context.Context, r api.Request, _ api.Host) (api.Result, error) {
	return api.Result{API: api.Version, Links: []string{r.URL}}, nil
}

func TestResultBoundary(t *testing.T) {
	p := examples.Hoster{Origin: origin}
	r := api.Request{API: api.Version, Method: api.PrepareDownload, URL: origin + "/item/a"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	out, err := sdk.Execute(ctx, p, r, fixture{}, func() api.Grant {
		calls++
		if calls == 2 {
			cancel()
		}
		return grant(p.Manifest())()
	})
	if err != api.Cancelled || !reflect.DeepEqual(out, api.Result{}) {
		t.Errorf("cancelled on final authorization: %v", err)
	}
	bad := hostWithLinks{p}
	if v, err := sdk.Execute(t.Context(), bad, r, fixture{}, grant(bad.Manifest())); err != api.Denied || !reflect.DeepEqual(v, api.Result{}) {
		t.Errorf("host released links: %v", err)
	}
}
