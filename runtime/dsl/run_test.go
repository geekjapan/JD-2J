package dsl_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/geekjapan/JD-2J/internal/broker"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	ir "github.com/geekjapan/JD-2J/pkg/pluginir"
	"github.com/geekjapan/JD-2J/pkg/sdk"
	"github.com/geekjapan/JD-2J/runtime/dsl"
)

const origin = "https://files.example"
const page = `<a data-item='{&quot;name&quot;:"alpha.bin"}' href="../data/a">Download</a>`

type replay struct {
	code   int
	text   string
	wait   bool
	cancel context.CancelFunc
}

func (*replay) NowMS() int64                              { return 1735689600000 }
func (*replay) Sleep(ctx context.Context, ms int64) error { <-ctx.Done(); return ctx.Err() }
func (h *replay) Fetch(ctx context.Context, f api.Fetch) (api.Response, error) {
	if f.Method != "GET" || f.Follow || !f.Session || f.URL != origin+"/item/alpha" {
		return api.Response{}, api.Denied
	}
	if h.cancel != nil {
		h.cancel()
	}
	if h.wait {
		<-ctx.Done()
		return api.Response{}, ctx.Err()
	}
	return api.Response{Status: h.code, Body: []byte(h.text)}, nil
}
func read(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("../../plugins/examples/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
func program(t *testing.T, name string) ir.Program {
	t.Helper()
	p, err := dsl.Parse(read(t, name+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if p.Manifest.Source.SHA256 != api.Sum(read(t, name+".md")) {
		t.Fatal("changed input")
	}
	return p
}

func run(ctx context.Context, p api.Plugin, h api.Host) (api.Result, error) {
	m := p.Manifest()
	grant := func() api.Grant {
		return api.Grant{Pinned: m.Digest(), User: m.Permissions, System: m.Permissions, Limits: m.Limits}
	}
	r := api.Request{API: api.Version, Method: m.Methods[0], URL: origin + "/item/alpha"}
	if h == nil {
		return broker.Execute(ctx, p, r, grant)
	}
	return sdk.Execute(ctx, p, r, h, grant)
}

func load(t *testing.T, p ir.Program) api.Plugin {
	t.Helper()
	data, err := dsl.Encode(p)
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := dsl.Load(data)
	if err != nil {
		t.Fatal(err)
	}
	return plugin
}

func TestRepeatable(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("JAVA_HOME", "")
	if _, err := exec.LookPath("java"); err == nil {
		t.Fatal("Java on test PATH")
	}
	session := load(t, program(t, "session"))
	direct, err := dsl.Load(read(t, "direct.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	result, err := run(t.Context(), direct, nil)
	if err != nil || result.Plan == nil || result.Plan.URL != origin+"/item/alpha" || result.Plan.Name != "sample.bin" {
		t.Fatal(result, err)
	}
	m := session.Manifest()
	m.Permissions.Origins[0] = "https://denied.example"
	m.Methods[0] = api.Authenticate
	target := origin + "/data/a"
	const count = 20
	start := time.Now()
	for range count {
		for _, tc := range []struct {
			plugin api.Plugin
			code   int
			want   api.Result
			err    error
		}{
			{session, 200, api.Result{API: api.Version, Metadata: &api.Metadata{Name: "alpha.bin"}, Links: []string{target}, Plan: api.DirectPlan(target, "alpha.bin", 1735689600000)}, nil},
			{session, 503, api.Result{}, api.Unavailable},
			{direct, 0, api.Result{API: api.Version, Plan: api.DirectPlan(origin+"/item/alpha", "sample.bin", 1735689600000)}, nil},
		} {
			got, err := run(t.Context(), tc.plugin, &replay{code: tc.code, text: page})
			if err != tc.err || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("%d: %#v %v", tc.code, got, err)
			}
		}
	}
	t.Logf("dsl-metrics java=absent runs=%d matches=%d elapsed_us=%d", 3*count, 3*count, time.Since(start).Microseconds())
}

func TestExecutionLimits(t *testing.T) {
	t.Run("dsl", func(t *testing.T) { checkExecutionLimits(t, load) })
	t.Run("wasm", func(t *testing.T) { checkExecutionLimits(t, loadWASM) })
}

func checkExecutionLimits(t *testing.T, loader func(*testing.T, ir.Program) api.Plugin) {
	for _, tc := range []struct {
		name string
		edit func(*ir.Program)
		want error
	}{
		{"steps", func(p *ir.Program) { p.Manifest.Limits.Steps = 7 }, api.Limit},
		{"memory", func(p *ir.Program) { p.Manifest.Limits.MemoryBytes = 112 }, api.Limit},
		{"requests", func(p *ir.Program) { p.Manifest.Limits.Requests = 0 }, api.Limit},
		{"response", func(p *ir.Program) { p.Manifest.Limits.ResponseBytes = 8 }, api.Limit},
		{"deadline", func(p *ir.Program) { p.Manifest.Limits.Millis = 12 }, api.Limit},
		{"cancel", func(*ir.Program) {}, api.Cancelled},
		{"second-plan", func(p *ir.Program) {
			body := &p.Functions[0].Body[1].Body
			*body = append(*body, (*body)[len(*body)-1])
		}, api.Invalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := program(t, "session")
			tc.edit(&p)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			h := &replay{code: 200, text: page, wait: tc.name == "deadline" || tc.name == "cancel"}
			if tc.name == "cancel" {
				h.cancel = cancel
			}
			got, err := run(ctx, loader(t, p), h)
			if err != tc.want || !reflect.DeepEqual(got, api.Result{}) {
				t.Fatal(got, err)
			}
		})
	}
	for _, bad := range []string{strings.Replace(page, "../data/a", "https://denied.example/x", 1), strings.Replace(page, "alpha.bin", "../x", 1), strings.Replace(page, "alpha.bin", `a.bin","name":"b.bin`, 1), strings.Replace(page, "<a", "<a></a><a", 1), "\xff"} {
		out, err := run(t.Context(), loader(t, program(t, "session")), &replay{code: 200, text: bad})
		if err == nil || !reflect.DeepEqual(out, api.Result{}) {
			t.Fatal("malformed response accepted")
		}
	}
	for old, repl := range map[string]string{"http.session.get": "shell", "metadata, session": "metadata", "runtime: dsl": "runtime: wasm", "op: regex": "op: repeat"} {
		if _, err := dsl.Load(bytes.Replace(read(t, "session.yaml"), []byte(old), []byte(repl), 1)); err == nil {
			t.Fatal(old)
		}
	}
}

func node(op, typ string, args ...ir.Node) ir.Node {
	return ir.Node{At: ir.Position{Line: 1, Column: 1}, Op: op, Type: typ, Args: args}
}
func literal(typ, s string) ir.Node {
	if typ == "text" {
		n := node("text", "string")
		n.Text = s
		return n
	}
	n := node(typ, typ)
	n.Text = s
	return n
}

func TestControlFlow(t *testing.T) {
	t.Run("dsl", func(t *testing.T) { checkControlFlow(t, load) })
	t.Run("wasm", func(t *testing.T) { checkControlFlow(t, loadWASM) })
}

func checkControlFlow(t *testing.T, loader func(*testing.T, ir.Program) api.Plugin) {
	p := program(t, "session")
	s := func(x string) ir.Node { return literal("text", x) }
	local := node("let", "void", s("a"))
	local.Name = "word"
	v := node("var", "string")
	v.Name = local.Name
	tmp := node("let", "void", v)
	tmp.Name = "tmp"
	set := node("set", "void", node("concat", "string", v, s("b")))
	set.Name = local.Name
	loop := node("repeat", "void")
	loop.Count = 3
	loop.Body = []ir.Node{tmp, set}
	mul := node("multiply", "i32", literal("i32", "2147483647"), literal("i32", "2"))
	equal := node("eq", "bool", mul, literal("i32", "-2"))
	skip := node("eq", "bool", node("http.location", "string"), s(""))
	cond := node("if", "void", node("or", "bool", equal, skip))
	cond.Body = []ir.Node{node("filename", "void", node("replace", "string", v, s("b"), s("z"))), node("size", "void", node("multiply", "i64", literal("i64", "3"), literal("i32", "4"))), node("return", "void")}
	fail := node("fail", "void")
	fail.Name = "unsupported"
	p.Functions[0].Body = []ir.Node{local, loop, cond, fail}
	out, err := run(t.Context(), loader(t, p), nil)
	if err != nil || out.Metadata == nil || out.Metadata.Name != "azzz" || out.Metadata.Size == nil || *out.Metadata.Size != 12 {
		t.Fatal(err)
	}
	p.Functions[0].Body[1].Count = 256
	if _, err = run(t.Context(), loader(t, p), nil); err != api.Limit {
		t.Fatal("loop step bound", err)
	}
	p.Functions[0].Body[1].Count = 257
	if !errors.Is(p.Validate(), api.Invalid) {
		t.Fatal("excess count")
	}
	p.Functions[0].Body = []ir.Node{node("filename", "void", node("replace", "string", s(strings.Repeat("a", 65536)), s("a"), s(strings.Repeat("x", 65536))))}
	if _, err = run(t.Context(), loader(t, p), nil); err != api.Limit {
		t.Fatal("unbounded replacement", err)
	}
	p.Manifest.Permissions.Features = append(p.Manifest.Permissions.Features, "sleep")
	p.Manifest.Limits.Millis = 10
	p.Functions[0].Body = []ir.Node{node("sleep", "void", literal("i64", "10"))}
	if _, err = run(t.Context(), loader(t, p), &replay{}); err != api.Limit {
		t.Fatal("sleep deadline", err)
	}
}

func TestDSLMethodSurface(t *testing.T) {
	for _, method := range []api.Method{api.MatchURL, api.NormalizeURL, api.ResolveLink, api.Authenticate, api.CheckAvailability} {
		p := program(t, "session")
		p.Manifest.Methods[0] = method
		p.Functions[0].Method = method
		p.Functions[0].Body = []ir.Node{node("return", "void")}
		b, err := dsl.Encode(p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = dsl.Load(b); err != api.Unsupported {
			t.Errorf("%s accepted", method)
		}
	}
	for _, method := range []api.Method{api.PrepareDownload, api.FetchMetadata} {
		p := program(t, "session")
		p.Manifest.Methods[0] = method
		p.Functions[0].Method = method
		p.Functions[0].Body = []ir.Node{node("return", "void")}
		if _, err := run(t.Context(), load(t, p), nil); err != api.Invalid {
			t.Errorf("empty %s accepted", method)
		}
	}
}

type locationHost struct {
	replay
	location string
}

func (h *locationHost) Fetch(ctx context.Context, f api.Fetch) (api.Response, error) {
	r, err := h.replay.Fetch(ctx, f)
	r.Location = h.location
	return r, err
}
func TestLocationBoundary(t *testing.T) {
	p := load(t, program(t, "session"))
	for _, n := range []int{8192, 8193} {
		h := locationHost{replay: replay{code: 200, text: page}, location: strings.Repeat("a", n)}
		out, err := run(t.Context(), p, &h)
		if n == 8192 && err != nil || n > 8192 && (err != api.Invalid || !reflect.DeepEqual(out, api.Result{})) {
			t.Fatal("Location", n, err)
		}
	}
}
