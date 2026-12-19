package inspect

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"

	backend "github.com/geekjapan/JD-2J/compiler/wasm"
	"github.com/geekjapan/JD-2J/internal/broker"
	"github.com/geekjapan/JD-2J/internal/network"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	ir "github.com/geekjapan/JD-2J/pkg/pluginir"
	"github.com/geekjapan/JD-2J/pkg/sdk"
	"github.com/geekjapan/JD-2J/runtime/dsl"
	"github.com/geekjapan/JD-2J/runtime/wasm"
	schema "github.com/santhosh-tekuri/jsonschema/v6"
)

const base = "https://origin.example"

func sample(method api.Method, status int) Check {
	input := base + "/in"
	return Check{Method: method, URL: input, Replay: &broker.Replay{Clock: 1, Steps: []broker.Exchange{{URL: input, Code: status}}}}
}

func TestInspectionBoundaries(t *testing.T) {
	for _, runtime := range []string{"dsl", "wasm"} {
		deny := func(c Check, live string, want error) {
			t.Helper()
			r, err := Run(t.Context(), c, runtime, live)
			if err == nil || want != nil && !errors.Is(err, want) || r.Result.Plan != nil || r.Candidate != "" {
				t.Fatalf("wanted %v, got %+v %v", want, r, err)
			}
		}
		c := sample(api.CrawlLinks, 302)
		c.Replay.Steps[0].Location = "https://other.example/file"
		deny(c, "", api.Denied)
		deny(c, base, api.Denied)
		c.OutputOrigin = "https://other.example"
		c.Replay.Steps[0].Code = 503
		c.Replay.Steps[0].Location = ""
		deny(c, "", api.Unsupported)
		c.Replay.Steps[0].Code = 302
		got, err := Run(t.Context(), c, runtime, "")
		if err != nil || got.Result.Status != "not-found" || len(got.Result.Links) > 0 {
			t.Fatal("missing Location", err)
		}
		c = sample(api.CheckAvailability, 302)
		c.Replay.Steps[0].Location = "https://other.example/next"
		deny(c, "", api.Denied)
		c.Replay.Steps[0].Location = "/in"
		c.Replay.Steps = append(c.Replay.Steps, c.Replay.Steps[0], c.Replay.Steps[0], c.Replay.Steps[0])
		deny(c, "", api.Limit)
		c.Replay = nil
		deny(c, "", api.Denied)
		deny(c, "https://other.example", api.Denied)
		c.URL = "https://127.0.0.1:1/path"
		deny(c, "https://127.0.0.1:1", nil)

		c = Check{Method: api.FetchMetadata, URL: base + "/f%2Fg", OutputOrigin: "https://out.example", File: &File{Base: "https://files.example/b", Group: "dir", Object: "id", Version: "v", Name: "f.bin", Size: new(int64)}}
		deny(c, base, api.Denied)
		r, err := Run(t.Context(), c, runtime, "")
		if err != nil || r.Result.URL != c.OutputOrigin+"/f%2Fg" || r.Candidate != c.File.Base+"/dir/id/v" || r.Result.Plan != nil || r.TransferAllowed || r.Replay {
			t.Fatal(err, r)
		}
		for _, bad := range []string{"..", "a/b", "%2e", "bad?query", "bad#fragment"} {
			c.File.Object = bad
			deny(c, "", api.Invalid)
		}
		c.File.Group = ""
		c.File.Object = ".."
		deny(c, "", api.Invalid)
		c.File.Object = "id"
		c.File.Name = "aux.bin"
		deny(c, "", api.Invalid)
		c.File.Name = "f.bin"
		for _, group := range []string{"", "dir"} {
			c.File.Group = group
			for _, path := range []string{"/a//b", "/a/./b", "/a/../b", "/a/%2E%2E/b", "/a%5Cb"} {
				c.File.Base = "https://files.example" + path
				deny(c, "", api.Invalid)
			}
		}
		c.File.Base = "https://files.example/b/"
		c.File.Name = "a\ufffe\uffff.bin"
		r, err = Run(t.Context(), c, runtime, "")
		if err != nil || r.Result.Metadata == nil || r.Result.Metadata.Name != c.File.Name || r.Candidate != "https://files.example/b/dir/id/v" {
			t.Fatalf("%s changed filename: %v %v", runtime, r.Result.Metadata, err)
		}
		c.File.Name = "aux.bin"
		deny(c, "", api.Invalid)
		c.File.Name = "file.bin"
		*c.File.Size = -1
		deny(c, "", api.Invalid)
	}
}

func TestInspectionReplayPath(t *testing.T) {
	for _, runtime := range []string{"dsl", "wasm"} {
		for _, path := range []string{"/資料", "/a%2Fb", "/a%2fb"} {
			c := sample(api.CheckAvailability, 200)
			c.URL = base + path
			c.Replay.Steps[0].URL = c.URL
			r, err := Run(t.Context(), c, runtime, "")
			if err != nil || !r.Available || len(r.Requests) != 1 {
				t.Fatalf("%s %s: %v", runtime, path, err)
			}
			u, _ := network.Parse(c.URL)
			if r.Requests[0][1] != u.RequestURI() {
				t.Fatalf("path changed: %v", r.Requests)
			}
			c.Replay.Steps[0].URL = base + "/a/b"
			if _, err = Run(t.Context(), c, runtime, ""); err != broker.Mismatch("requests") {
				t.Fatalf("different path accepted: %v", err)
			}
		}
	}
}

type binaryPage struct {
	api.Host
	status int
}

func (page binaryPage) Fetch(_ context.Context, f api.Fetch) (api.Response, error) {
	if !f.SkipBody || !f.Session || f.Follow != (page.status != 302) {
		return api.Response{}, api.Denied
	}
	return api.Response{Status: page.status, Body: []byte{255}, Location: base + "/file"}, nil
}

func TestInspectionIgnoresBinaryBody(t *testing.T) {
	for _, runtime := range []string{"dsl", "wasm"} {
		for code, want := range map[int]string{200: "ok", 302: "ok", 429: "temporary"} {
			method := api.CheckAvailability
			if code == 302 {
				method = api.CrawlLinks
			}
			c := sample(method, code)
			u, _ := network.Parse(c.URL)
			program, _, err := c.program(u)
			if err != nil {
				t.Fatal(err)
			}
			p, err := load(program, runtime)
			if err != nil {
				t.Fatal(err)
			}
			m := p.Manifest()
			req := api.Request{API: api.Version, Method: method, URL: c.URL}
			out, err := sdk.Execute(t.Context(), p, req, binaryPage{status: code}, func() api.Grant {
				return api.Grant{Pinned: m.Digest(), User: m.Permissions, System: m.Permissions, Limits: m.Limits}
			})
			if err != nil || out.Status != want || code == 302 && len(out.Links) != 1 {
				t.Fatal(runtime, code, out, err)
			}
		}
	}
}

func TestInspectionContract(t *testing.T) {
	compiler := schema.NewCompiler()
	const prefix = "https://jd-2j.invalid/schemas/"
	for _, name := range []string{"permissions/1.0", "plugin-manifest/1.0", "plugin-ir/1.2", "dsl/1.2"} {
		raw, err := os.ReadFile("../../schemas/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		obj, err := schema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if err = compiler.AddResource(prefix+name+".json", obj); err != nil {
			t.Fatal(err)
		}
	}
	contract, err := compiler.Compile(prefix + "dsl/1.2.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []api.Method{api.CrawlLinks, api.CheckAvailability, api.FetchMetadata} {
		c := sample(method, 200)
		if method == api.FetchMetadata {
			c.File = &File{Base: base, Group: "folder", Object: "doc", Version: "current", Name: "a", Size: new(int64)}
			c.OutputOrigin = base
		}
		u, _ := network.Parse(c.URL)
		p, _, err := c.program(u)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := p.Canonical()
		if err != nil {
			t.Fatal(err)
		}
		obj, err := schema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if err = contract.Validate(obj); err != nil {
			t.Fatal(err)
		}
		image, err := backend.Compile(raw)
		if err != nil {
			t.Fatal(err)
		}
		for _, load := range []func([]byte) (api.Plugin, error){dsl.Load, dsl.LoadObservation} {
			if _, err = load(raw); !errors.Is(err, api.UnknownVersion) {
				t.Fatal("cross-schema DSL", err)
			}
		}
		for _, load := range []func([]byte) (api.Plugin, error){wasm.Load, wasm.LoadObservation} {
			if _, err = load(image); !errors.Is(err, api.UnknownVersion) {
				t.Fatal("cross-schema WASM", err)
			}
		}
		p.Manifest.Permissions.Features = []string{"download"}
		if !errors.Is(p.Validate(), api.Denied) {
			t.Fatal("transfer permission accepted")
		}
	}
	c := sample(api.CheckAvailability, 200)
	u, _ := network.Parse(c.URL)
	p, _, _ := c.program(u)
	p.Manifest.Kind = "crawler"
	if !errors.Is(p.Validate(), api.Unsupported) {
		t.Fatal("availability on wrong plugin kind")
	}
	p.Manifest.Kind = "hoster"
	for _, features := range [][]string{{"http"}, {"session"}} {
		p.Manifest.Permissions.Features = features
		if !errors.Is(p.Validate(), api.Denied) {
			t.Fatal("incomplete permission accepted")
		}
	}
	p.Manifest.Permissions.Features = []string{"http", "session"}
	p.Functions[0].Body = []ir.Node{node("exclusive", "void")}
	if !errors.Is(p.Validate(), api.Unsupported) {
		t.Fatal("private instruction accepted")
	}
}
