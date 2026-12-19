package dsl_test

import (
	"bytes"
	"context"
	"os/exec"
	"reflect"
	"testing"
	"time"

	backend "github.com/geekjapan/JD-2J/compiler/wasm"
	"github.com/geekjapan/JD-2J/internal/broker"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	ir "github.com/geekjapan/JD-2J/pkg/pluginir"
	"github.com/geekjapan/JD-2J/pkg/sdk"
	"github.com/geekjapan/JD-2J/runtime/dsl"
	"github.com/geekjapan/JD-2J/runtime/wasm"
)

func image(t *testing.T, p ir.Program) []byte {
	t.Helper()
	data, err := p.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	a, err := backend.Compile(data)
	if err != nil {
		t.Fatal(err)
	}
	b, err := backend.Compile(data)
	if err != nil || !bytes.Equal(a, b) {
		t.Fatal("non-reproducible module", err)
	}
	return a
}

func loadWASM(t *testing.T, p ir.Program) api.Plugin {
	t.Helper()
	plugin, err := wasm.Load(image(t, p))
	if err != nil {
		t.Fatal(err)
	}
	return plugin
}

func TestWASMGenerated(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("JAVA_HOME", "")
	if _, err := exec.LookPath("java"); err == nil {
		t.Fatal("unexpected Java")
	}
	for _, name := range []string{"direct", "session"} {
		p, err := dsl.Parse(read(t, name+".yaml"))
		if err != nil {
			t.Fatal(err)
		}
		code := image(t, p)
		reference := load(t, p)
		for _, status := range []int{200, 503} {
			h := &replay{code: status, text: page}
			expected, want := run(t.Context(), reference, h)
			for i := range 5 {
				start := time.Now()
				plugin, err := wasm.Load(code)
				if err != nil {
					t.Fatal(err)
				}
				actual, err := run(t.Context(), plugin, h)
				elapsed := time.Since(start)
				if err != want || !reflect.DeepEqual(expected, actual) {
					t.Fatalf("%s %d: %v %#v, want %v %#v", name, status, err, actual, want, expected)
				}
				if status == 200 && name == "session" {
					t.Logf("wasm-init trial=%d us=%d bytes=%d", i+1, elapsed.Microseconds(), len(code))
				}
			}
		}
		if _, err := wasm.LoadObservation(code); err != api.UnknownVersion {
			t.Fatal(err)
		}
		for _, bad := range [][]byte{code[:len(code)-1], append(bytes.Clone(code), 0, 1, 0), bytes.Clone(code)} {
			bad[len(bad)-1] ^= 1
			if _, err := wasm.Load(bad); err == nil {
				t.Fatal("unverified module")
			}
		}
		if _, err := wasm.Load(append(code, 8, 1, 0)); err == nil {
			t.Fatal("start section")
		}
	}
}

type counted struct {
	api.Plugin
	n    int
	fail error
}

func (p *counted) Invoke(ctx context.Context, r api.Request, h api.Host) (api.Result, error) {
	p.n++
	if p.fail != nil {
		return api.Result{}, p.fail
	}
	return p.Plugin.Invoke(ctx, r, h)
}

func TestDispatchOnce(t *testing.T) {
	p, err := dsl.Parse(read(t, "direct.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	d, w := &counted{Plugin: load(t, p)}, &counted{Plugin: loadWASM(t, p)}
	req := api.Request{API: api.Version, Method: api.PrepareDownload, URL: origin + "/item/alpha"}
	variants := []api.Plugin{w, d}
	grant := func(runtime string) api.Grant {
		m := p.Manifest
		m.Runtime = runtime
		return api.Grant{Pinned: m.Digest(), User: m.Permissions, System: m.Permissions, Limits: m.Limits}
	}
	for _, tc := range []struct {
		variants                []api.Plugin
		prefer, runtime, reason string
	}{
		{variants, "", "dsl", "dsl_first"},
		{variants, "wasm", "wasm", "configured"},
		{variants[:1], "", "wasm", "only_variant"},
	} {
		for _, fail := range []error{nil, api.Unsupported, api.RetryUnsafe, api.Unavailable, api.Denied} {
			d.n, w.n = 0, 0
			d.fail, w.fail = fail, fail
			got, choice, err := broker.Dispatch(t.Context(), tc.variants, tc.prefer, req, grant)
			if err != fail || choice.Runtime != tc.runtime || choice.Reason != tc.reason || choice.ID != p.Manifest.ID ||
				w.n+d.n != 1 || (choice.Runtime == "wasm") != (w.n == 1) || (got.Plan == nil) != (fail != nil) {
				t.Fatal(err, choice, w.n, d.n, got)
			}
			if fail == nil {
				t.Logf("selected=%s reason=%s", choice.Runtime, choice.Reason)
			}
		}
	}
	for _, tc := range []struct {
		choices []api.Plugin
		prefer  string
	}{
		{nil, ""}, {variants, "legacy"}, {[]api.Plugin{w, w}, ""}, {variants[:1], "dsl"},
		{[]api.Plugin{w, load(t, program(t, "session"))}, ""},
	} {
		if _, _, err := sdk.Select(tc.choices, tc.prefer); err == nil {
			t.Fatal("unsafe selection")
		}
	}
	d.n, w.n = 0, 0
	if _, _, err := broker.Dispatch(t.Context(), variants, "wasm", req, func(string) api.Grant { return grant("dsl") }); err != api.Denied || w.n+d.n != 0 {
		t.Fatal(err)
	}
}

func TestWASMGuard(t *testing.T) {
	p := program(t, "session")
	original := loadWASM(t, p)
	m := original.Manifest()
	m.Methods[0] = api.Authenticate
	m.Permissions.Origins[0] = "https://denied.example"
	if original.Manifest().Methods[0] != api.CrawlLinks || original.Manifest().Permissions.Origins[0] != origin {
		t.Fatal("mutable grant")
	}
	var h countedFetch
	p.Manifest.Limits.Requests = 2
	first := p.Functions[0].Body[0]
	next := first
	next.Name = "second"
	p.Functions[0].Body = []ir.Node{first, next}
	if _, err := run(t.Context(), loadWASM(t, p), &h); err != api.Unavailable || h.n != 1 {
		t.Fatal("repeated failed host call", h.n, err)
	}
}

type countedFetch struct {
	replay
	n int
}

func (h *countedFetch) Fetch(context.Context, api.Fetch) (api.Response, error) {
	h.n++
	return api.Response{}, api.Unavailable
}
