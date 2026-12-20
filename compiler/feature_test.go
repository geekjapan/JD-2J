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

func TestFeatureCapture(t *testing.T) {
	p := title("1")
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
	for _, invalid := range []bool{false, true} {
		p := title("1")
		if invalid {
			p.Functions[0].Body[0].Op = "download"
		}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		obj, err := schema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if (s.Validate(obj) != nil) != invalid {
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
