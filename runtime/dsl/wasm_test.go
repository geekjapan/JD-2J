package dsl_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	backend "github.com/geekjapan/JD-2J/compiler/wasm"
	"github.com/geekjapan/JD-2J/internal/broker"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	ir "github.com/geekjapan/JD-2J/pkg/pluginir"
	"github.com/geekjapan/JD-2J/pkg/sdk"
	"github.com/geekjapan/JD-2J/runtime/dsl"
	"github.com/geekjapan/JD-2J/runtime/wasm"
	"github.com/tetratelabs/wazero"
	guest "github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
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
				batch := 1
				if status == 200 && name == "session" {
					batch = 100
				}
				var start time.Time
				var ready time.Duration
				entries := 0
				ctx := t.Context()
				if batch > 1 {
					ctx = experimental.WithFunctionListenerFactory(ctx, experimental.FunctionListenerFactoryFunc(func(def guest.FunctionDefinition) experimental.FunctionListener {
						if !slices.Contains(def.ExportNames(), string(api.CrawlLinks)) {
							return nil
						}
						return experimental.FunctionListenerFunc(func(context.Context, guest.Module, guest.FunctionDefinition, []uint64, experimental.StackIterator) {
							ready += time.Since(start)
							entries++
						})
					}))
				}
				total := time.Now()
				for range batch {
					start = time.Now()
					plugin, err := wasm.Load(code)
					if err != nil {
						t.Fatal(err)
					}
					actual, err := run(ctx, plugin, h)
					if err != want || !reflect.DeepEqual(expected, actual) {
						t.Fatalf("%s %d: %v %#v, want %v %#v", name, status, err, actual, want, expected)
					}
				}
				if batch > 1 {
					elapsed := time.Since(total)
					if entries != batch || ready <= 0 || ready > elapsed {
						t.Fatal("invalid startup clock or guest entry count", entries, ready, elapsed)
					}
					t.Logf("wasm-init trial=%d us=%d bytes=%d batch=%d ready_ns=%d total_ns=%d", i+1, ready.Microseconds()/int64(batch), len(code), entries, ready.Nanoseconds(), elapsed.Nanoseconds())
				}
			}
		}
		if _, err := wasm.LoadObservation(code); err != api.UnknownVersion {
			t.Fatal(err)
		}
		for _, bad := range [][]byte{bytes.Clone(code[:len(code)-1]), append(bytes.Clone(code), 0, 1, 0), bytes.Clone(code)} {
			bad[len(bad)-1] ^= 1
			if _, err := wasm.Load(bad); err == nil {
				t.Fatal("unverified module")
			}
		}
	}
}

func TestRejectStartSection(t *testing.T) {
	code := image(t, program(t, "session"))
	// Insert a valid call to the first defined function before the code section.
	for i := 8; i < len(code); {
		size, n := binary.Uvarint(code[i+1:])
		if n <= 0 || size > uint64(len(code)-i-1-n) {
			t.Fatal("invalid control module")
		}
		if code[i] == 10 {
			altered := append(bytes.Clone(code[:i]), 8, 1, 2)
			altered = append(altered, code[i:]...)
			rt := wazero.NewRuntimeWithConfig(t.Context(), wazero.NewRuntimeConfigInterpreter())
			defer rt.Close(t.Context())
			if _, err := rt.CompileModule(t.Context(), altered); err != nil {
				t.Fatal("invalid test module", err)
			}
			if _, err := wasm.Load(altered); err != api.Denied {
				t.Fatal("start section", err)
			}
			if _, err := wasm.Load(code); err != nil {
				t.Fatal("clean version unavailable", err)
			}
			return
		}
		i += 1 + n + int(size)
	}
	t.Fatal("missing code section")
}

type counted struct {
	api.Plugin
	n       int
	fail    error
	fixture api.Host
}

func (p *counted) Invoke(ctx context.Context, r api.Request, h api.Host) (api.Result, error) {
	p.n++
	if p.fail != nil {
		return api.Result{}, p.fail
	}
	if p.fixture != nil {
		h = p.fixture
	}
	return p.Plugin.Invoke(ctx, r, h)
}

func approved(p ir.Program) func(string) api.Grant {
	return func(runtime string) api.Grant {
		m := p.Manifest
		m.Runtime = runtime
		return api.Grant{Pinned: m.Digest(), User: m.Permissions, System: m.Permissions, Limits: m.Limits}
	}
}

func TestDispatchOnce(t *testing.T) {
	p, err := dsl.Parse(read(t, "direct.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	d, w := &counted{Plugin: load(t, p)}, &counted{Plugin: loadWASM(t, p)}
	req := api.Request{API: api.Version, Method: api.PrepareDownload, URL: origin + "/item/alpha"}
	variants := []api.Plugin{w, d}
	grant := approved(p)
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
		if _, _, err := sdk.Select(tc.choices, tc.prefer, req, grant); err == nil {
			t.Fatal("unsafe selection")
		}
	}
	d.n, w.n = 0, 0
	if _, _, err := broker.Dispatch(t.Context(), variants, "wasm", req, func(string) api.Grant { return grant("dsl") }); err != api.Denied || w.n+d.n != 0 {
		t.Fatal(err)
	}
	w.fail, d.fail = nil, nil
	wasmOnly := func(string) api.Grant { return grant("wasm") }
	if _, _, err := broker.Dispatch(t.Context(), variants, "dsl", req, wasmOnly); err != api.Denied || w.n+d.n != 0 {
		t.Fatal("explicit preference", err)
	}
	if _, _, err := broker.Dispatch(t.Context(), variants, "", req, func(string) api.Grant { return api.Grant{} }); err != api.Denied || w.n+d.n != 0 {
		t.Fatal("no grants", err)
	}
	got, choice, err := broker.Dispatch(t.Context(), variants, "", req, wasmOnly)
	if err != nil || choice.Runtime != "wasm" || choice.Reason != "dsl_denied" || got.Plan == nil || w.n != 1 || d.n != 0 {
		t.Fatal("grant-aware selection", choice, err, got, w.n, d.n)
	}
	t.Logf("selected=%s reason=%s", choice.Runtime, choice.Reason)
	w.n = 0
	checks := 0
	_, _, err = broker.Dispatch(t.Context(), variants, "", req, func(rt string) api.Grant {
		checks++
		if checks == 1 {
			return grant(rt)
		}
		return api.Grant{}
	})
	if err != api.Denied || w.n+d.n != 0 {
		t.Fatal("revoked between selection and execution", err)
	}
}

func TestDispatchAfterFetch(t *testing.T) {
	p := program(t, "session")
	h := &countedFetch{replay: replay{code: 503}}
	d := &counted{Plugin: load(t, p), fixture: h}
	w := &counted{Plugin: loadWASM(t, p), fixture: h}
	r := api.Request{API: api.Version, Method: api.CrawlLinks, URL: origin + "/item/alpha"}
	got, choice, err := broker.Dispatch(t.Context(), []api.Plugin{d, w}, "wasm", r, approved(p))
	if err != api.Unavailable || !reflect.DeepEqual(got, api.Result{}) || choice.Runtime != "wasm" || choice.Reason != "configured" || w.n != 1 || d.n != 0 || h.n != 1 {
		t.Fatal(err, got, choice, w.n, d.n, h.n)
	}
	t.Log("session GET=1 status=503 returned=unavailable wasm=1 dsl=0")
}

func TestDispatchComplex(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("JAVA_HOME", "")
	if _, err := exec.LookPath("java"); err == nil {
		t.Fatal("unexpected Java")
	}
	p := program(t, "session")
	body := p.Functions[0].Body[1].Body
	name := node("var", "string")
	name.Name = "name"
	compress := node("set", "void", node("replace", "string", name, literal("text", "aa"), literal("text", "a")))
	compress.Name = name.Name
	loop := node("repeat", "void")
	loop.Count = 3
	loop.Body = []ir.Node{compress}
	p.Functions[0].Body[1].Body = append([]ir.Node{body[0], loop}, body[1:]...)
	h := &countedFetch{now: time.Now().UnixMilli(), replay: replay{code: 200, text: strings.Replace(page, "alpha.bin", "aaaaaaaa.bin", 1)}}
	d := &counted{Plugin: load(t, p), fixture: h}
	w := &counted{Plugin: loadWASM(t, p), fixture: h}
	r := api.Request{API: api.Version, Method: api.CrawlLinks, URL: origin + "/item/alpha"}
	got, choice, err := broker.Dispatch(t.Context(), []api.Plugin{d, w}, "wasm", r, approved(p))
	target := origin + "/data/a"
	want := api.Result{API: api.Version, Metadata: &api.Metadata{Name: "a.bin"}, Links: []string{target}, Plan: api.DirectPlan(target, "a.bin", h.NowMS())}
	if err != nil || !reflect.DeepEqual(got, want) || choice.Runtime != "wasm" || choice.Reason != "configured" || h.n != 1 || d.n != 0 || w.n != 1 {
		t.Fatal(err, got, choice, h.n, d.n, w.n)
	}
	t.Log("complex session GET=1 parse=html,json,regex repeat=3 selected=wasm reason=configured plan=verified")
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
	n   int
	now int64
}

func (h *countedFetch) NowMS() int64 { return h.now }

func (h *countedFetch) Fetch(ctx context.Context, f api.Fetch) (api.Response, error) {
	h.n++
	if h.code != 0 {
		return h.replay.Fetch(ctx, f)
	}
	return api.Response{}, api.Unavailable
}
