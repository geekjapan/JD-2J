package compiler_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/geekjapan/JD-2J/compiler"
	backend "github.com/geekjapan/JD-2J/compiler/wasm"
	"github.com/geekjapan/JD-2J/internal/broker"
	"github.com/geekjapan/JD-2J/internal/observation"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	ir "github.com/geekjapan/JD-2J/pkg/pluginir"
	"github.com/geekjapan/JD-2J/runtime/dsl"
	"github.com/geekjapan/JD-2J/runtime/wasm"
	schema "github.com/santhosh-tekuri/jsonschema/v6"
)

func title(group string) ir.Program {
	n := node("i32", "i32")
	n.Text = group
	capture := node("capture", "optional", node("http.get", "string", node("input", "string")), literal(`(?is)<(title)>(.*?)</title>`), n)
	p := input(node("observe.optional", "void", capture), node("return", "void"))
	p.Schema = ir.FeatureVersion
	return p
}

func loadFeatures(t *testing.T, p ir.Program) []api.Plugin {
	t.Helper()
	var plugins []api.Plugin
	raw, err := p.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	compiled, err := compiler.Compile(raw)
	if err != nil {
		t.Fatal(err)
	}
	module, err := backend.Compile(compiled.IR)
	if err != nil {
		t.Fatal(err)
	}
	for _, loader := range []struct {
		doc     []byte
		allowed func([]byte) (api.Plugin, error)
		other   []func([]byte) (api.Plugin, error)
	}{
		{compiled.DSL, dsl.LoadFeature, []func([]byte) (api.Plugin, error){dsl.Load, dsl.LoadObservation, dsl.LoadInspection}},
		{module, wasm.LoadFeature, []func([]byte) (api.Plugin, error){wasm.Load, wasm.LoadObservation, wasm.LoadInspection}},
	} {
		for _, wrong := range loader.other {
			if _, err := wrong(loader.doc); err != api.UnknownVersion {
				t.Fatal("wrong loader", err)
			}
		}
		plugin, err := loader.allowed(loader.doc)
		if err != nil {
			t.Fatal(err)
		}
		plugins = append(plugins, plugin)
	}
	return plugins
}

func TestFeatureCapture(t *testing.T) {
	for _, plugin := range loadFeatures(t, title("1")) {
		req := api.Request{API: api.Version, URL: base + "/item/a", Method: api.FetchMetadata}
		for _, x := range []struct{ body, kind, text string }{
			{"<title>first</title><title>second</title>", "text", "first"},
			{"<TITLE>再開\n範囲</TITLE>", "text", "再開\n範囲"},
			{"<title></title>", "text", ""}, {"<p>empty</p>", "null", ""},
		} {
			script := broker.Replay{Clock: 1, Steps: []broker.Exchange{{URL: req.URL, Code: 200, Body: x.body}}}
			out, err := broker.Inspect(t.Context(), plugin, req, observation.Input{}, script)
			if err != nil || out.Scalar == nil || *out.Scalar != (observation.Scalar{Kind: x.kind, Value: x.text}) ||
				out.Result.Plan != nil || len(out.Requests) != 1 {
				t.Fatal("wrong observation", out, err)
			}
		}
	}
}

func integerObservation(text string) ir.Program {
	n := node("i32", "i32")
	n.Text = text
	p := input(node("observe.i32", "void", n), node("return", "void"))
	p.Schema = ir.FeatureVersion
	p.Manifest.Permissions.Features = []string{"metadata"}
	p.Manifest.Limits.Requests = 0
	return p
}

func TestFeatureInteger(t *testing.T) {
	for _, value := range []string{"-2147483648", "-1", "0", "1", "2147483647"} {
		p := integerObservation(value)
		for _, plugin := range loadFeatures(t, p) {
			req := api.Request{API: api.Version, URL: base + "/item/a", Method: api.FetchMetadata}
			out, err := broker.Inspect(t.Context(), plugin, req, observation.Input{}, broker.Replay{Clock: 1})
			if err != nil || out.Scalar == nil || *out.Scalar != (observation.Scalar{Kind: "i32", Value: value}) ||
				len(out.Requests) != 0 || out.Result.Plan != nil {
				t.Fatal("integer observation", value, out, err)
			}
		}
	}
	for _, value := range []string{"-2147483649", "2147483648", "00", "+1", "-0", "1.0", ""} {
		if integerObservation(value).Validate() == nil {
			t.Fatal("invalid i32", value)
		}
	}
	for _, schema := range []string{ir.Version, ir.ObservationVersion, ir.InspectionVersion} {
		p := integerObservation("1")
		p.Schema = schema
		if p.Validate() == nil {
			t.Fatal("wrong schema", schema)
		}
	}
	p := integerObservation("0")
	n := p.Functions[0].Body[0].Args[0]
	for _, invalid := range []ir.Node{literal("0"), node("multiply", "i32", n, n)} {
		p.Functions[0].Body[0].Args[0] = invalid
		if p.Validate() == nil {
			t.Fatal("expected an integer literal", invalid.Op)
		}
	}
}

func TestFeatureBoundaries(t *testing.T) {
	for _, x := range []string{"2", "-1", "2147483648"} {
		if title(x).Validate() == nil {
			t.Fatal("invalid group", x)
		}
	}
	for _, pattern := range []string{"a(?=x)", `(a)\1`, strings.Repeat("a", 1025), strings.Repeat("(a)", 17)} {
		p := title("0")
		p.Functions[0].Body[0].Args[0].Args[1] = literal(pattern)
		if p.Validate() == nil {
			t.Fatal("unbounded or unsupported pattern accepted")
		}
	}
	for _, v := range []string{ir.Version, ir.ObservationVersion, ir.InspectionVersion} {
		p := title("0")
		p.Schema = v
		if p.Validate() == nil {
			t.Fatal("unexpected feature in old schema")
		}
	}
	p := title("0")
	p.Manifest.Permissions.Features = []string{"download", "http", "metadata"}
	if !errors.Is(p.Validate(), api.Denied) {
		t.Fatal("download privilege")
	}
}

func TestFeatureSchema(t *testing.T) {
	c := schema.NewCompiler()
	root := "https://jd-2j.invalid/schemas/"
	for _, name := range []string{"permissions/1.0", "plugin-manifest/1.0", "plugin-ir/1.3", "dsl/1.3"} {
		data, err := os.ReadFile("../schemas/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		obj, err := schema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if err = c.AddResource(root+name+".json", obj); err != nil {
			t.Fatal(err)
		}
	}
	s, err := c.Compile(root + "dsl/1.3.json")
	if err != nil {
		t.Fatal(err)
	}
	bad := title("1")
	bad.Functions[0].Body[0].Op = "download"
	for _, test := range []struct {
		program ir.Program
		valid   bool
	}{{title("1"), true}, {integerObservation("-1"), true}, {bad, false}} {
		raw, err := json.Marshal(test.program)
		if err != nil {
			t.Fatal(err)
		}
		obj, err := schema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if (s.Validate(obj) == nil) != test.valid {
			t.Fatal("mismatched feature schema")
		}
	}
}

func TestFeatureJavaTrim(t *testing.T) {
	for raw, want := range map[string]string{
		"\x00\t a  b\r\n\x1f": "a  b",
		"\u00a0x\u00a0":       "\u00a0x\u00a0",
		" \u3000文\u3000 ":     "\u3000文\u3000",
		"   ":                 "",
	} {
		p := input(node("observe.text", "void", node("java.trim", "string", literal(raw))), node("return", "void"))
		if err := p.Validate(); err == nil {
			t.Fatal("trim escaped the feature loader")
		}
		p.Schema = ir.FeatureVersion
		src, err := p.Canonical()
		if err != nil {
			t.Fatal(err)
		}
		plugin, err := dsl.LoadFeature(src)
		if err != nil {
			t.Fatal(err)
		}
		req := api.Request{API: api.Version, URL: base + "/item/a", Method: api.FetchMetadata}
		out, err := broker.Inspect(t.Context(), plugin, req, observation.Input{}, broker.Replay{Clock: 1})
		if err != nil || out.Scalar == nil || *out.Scalar != (observation.Scalar{Kind: "text", Value: want}) || len(out.Requests) != 0 || out.Result.Plan != nil {
			t.Fatalf("trim(%q): %v %v", raw, out.Scalar, err)
		}
	}
}
