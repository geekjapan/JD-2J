package compiler_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/geekjapan/JD-2J/compiler"
	"github.com/geekjapan/JD-2J/internal/broker"
	"github.com/geekjapan/JD-2J/internal/observation"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	ir "github.com/geekjapan/JD-2J/pkg/pluginir"
	"github.com/geekjapan/JD-2J/plugins/examples"
	"github.com/geekjapan/JD-2J/runtime/dsl"
	schema "github.com/santhosh-tekuri/jsonschema/v6"
)

const base = "https://fixture.example"

func node(op, typ string, args ...ir.Node) ir.Node {
	return ir.Node{Op: op, Type: typ, At: ir.Position{Line: 1, Column: 1}, Args: args}
}
func literal(text string) ir.Node { n := node("text", "string"); n.Text = text; return n }
func input(body ...ir.Node) ir.Program {
	m := examples.Hoster{Origin: base}.Manifest()
	m.Runtime = "dsl"
	m.Methods = []api.Method{api.FetchMetadata}
	m.Permissions.Features = []string{"http", "metadata", "session"}
	m.Limits.Requests = 3
	return ir.Program{Schema: ir.ObservationVersion, Manifest: m, Functions: []ir.Function{{Method: m.Methods[0], Body: body}}}
}
func compile(t *testing.T, p ir.Program) api.Plugin {
	t.Helper()
	bytes, err := p.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	a, err := compiler.Compile(bytes)
	if err != nil {
		t.Fatal(err)
	}
	b, err := compiler.Compile(bytes)
	if err != nil || !reflect.DeepEqual(a, b) {
		t.Fatal("nondeterministic", err)
	}
	q, err := ir.Parse(a.IR)
	if err != nil || !reflect.DeepEqual(q.Manifest, p.Manifest) {
		t.Fatal(err)
	}
	plugin, err := dsl.LoadObservation(a.DSL)
	if err != nil {
		t.Fatal(err)
	}
	return plugin
}

func TestObservationContract(t *testing.T) {
	value := node("property.text", "optional", literal("title"))
	cond := node("if", "void", node("is.null", "bool", value))
	cond.Body = []ir.Node{node("not.found", "void")}
	p := input(cond, node("filename", "void", node("required", "string", value)), node("candidate", "void", literal(base+"/example")), node("available", "void"))
	plugin := compile(t, p)
	r := api.Request{API: api.Version, Method: api.FetchMetadata, URL: base + "/item/file"}
	script := broker.Replay{Clock: 12345}
	if _, err := plugin.Invoke(t.Context(), r, nil); err != api.Denied {
		t.Fatal("ran outside observation")
	}
	absent, err := broker.Inspect(t.Context(), plugin, r, observation.Input{}, script)
	if err != nil || absent.Result.Status != "not-found" || absent.Candidate != "" || absent.Available {
		t.Fatal(err)
	}
	actual, err := broker.Inspect(t.Context(), plugin, r, observation.Input{Text: map[string]string{"title": "original.bin"}}, script)
	if err != nil || actual.Result.Metadata.Name != "original.bin" || actual.Result.Plan != nil || actual.Candidate != base+"/example" || !actual.Available {
		t.Fatal(err)
	}
	bad, err := broker.Inspect(t.Context(), plugin, r, observation.Input{Text: map[string]string{"title": ""}}, script)
	if err != api.Invalid || !reflect.DeepEqual(bad, broker.Observation{}) {
		t.Fatal("empty and missing collapsed", err)
	}
	r.AccountRef = "previous"
	if _, err := broker.Inspect(t.Context(), plugin, r, observation.Input{}, script); err != api.Denied {
		t.Fatal(err)
	}
	encoded, err := dsl.Encode(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = dsl.Load(encoded); err != api.UnknownVersion {
		t.Fatal("observation in regular loader")
	}
	p.Schema = ir.Version
	if !errors.Is(p.Validate(), api.Unsupported) {
		t.Fatal("new instruction in 1.0")
	}
	p.Schema = ir.ObservationVersion
	p.Manifest.Permissions.Features = []string{"download", "metadata"}
	if !errors.Is(p.Validate(), api.Denied) {
		t.Fatal("transfer permitted")
	}
	old, err := os.ReadFile("../plugins/examples/direct.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = dsl.LoadObservation(old); err != api.UnknownVersion {
		t.Fatal("regular program in lab")
	}
}

func TestObservationReplay(t *testing.T) {
	flag := node("bool", "bool")
	flag.Text = "true"
	program := input(node("follow", "void", flag), node("visit", "void", node("input", "string")), node("filename", "void", node("required", "string", node("redirect", "optional"))))
	p := compile(t, program)
	r := api.Request{API: api.Version, Method: api.FetchMetadata, URL: base + "/item/file"}
	script := broker.Replay{Clock: 12345, Steps: []broker.Exchange{
		{URL: r.URL, Code: 302, SetCookie: "sample=true; Path=/", Location: "/final"},
		{URL: base + "/final", Code: 200, Cookie: "sample=true", Location: "data.bin"},
	}}
	out, err := broker.Inspect(t.Context(), p, r, observation.Input{}, script)
	if err != nil || !out.Cookie || len(out.Requests) != 2 || out.Result.Metadata.Name != "data.bin" || !out.Follow {
		t.Fatal(err)
	}
	noFollow := compile(t, input(node("visit", "void", node("input", "string"))))
	if _, err = broker.Inspect(t.Context(), noFollow, r, observation.Input{}, script); err != broker.Mismatch("requests") {
		t.Fatal("unconsumed replay step hidden", err)
	}
	script.Steps[1].Cookie = ""
	if _, err = broker.Inspect(t.Context(), p, r, observation.Input{}, script); err != broker.Mismatch("cookie") {
		t.Fatal("wrong cookie accepted", err)
	}
	script.Steps = nil
	if _, err = broker.Inspect(t.Context(), p, r, observation.Input{}, script); err != broker.Mismatch("requests") {
		t.Fatal("left replay", err)
	}
}

func TestObservationSchemas(t *testing.T) {
	doc, err := input(node("normalize", "void", node("input", "string"))).Canonical()
	if err != nil {
		t.Fatal(err)
	}
	c := schema.NewCompiler()
	for _, name := range []string{"permissions/1.0", "plugin-manifest/1.0", "plugin-ir/1.1", "dsl/1.1"} {
		data, err := os.ReadFile("../schemas/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		obj, err := schema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if err = c.AddResource("https://jd-2j.invalid/schemas/"+name+".json", obj); err != nil {
			t.Fatal(err)
		}
	}
	compiled, err := c.Compile("https://jd-2j.invalid/schemas/dsl/1.1.json")
	if err != nil {
		t.Fatal(err)
	}
	validate := func(data []byte) error {
		value, err := schema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		return compiled.Validate(value)
	}
	if err := validate(doc); err != nil {
		t.Fatal(err)
	}
	for _, runtime := range []string{"legacy", "wasm", "sdk"} {
		p := input(node("normalize", "void", node("input", "string")))
		p.Manifest.Runtime = runtime
		data, err := p.Canonical()
		if err != nil || validate(data) == nil {
			t.Fatal("wrong runtime in DSL schema", runtime, err)
		}
		if _, err := compiler.Compile(data); err != api.Unsupported {
			t.Fatal("compiler advertised an unusable DSL", runtime, err)
		}
	}
	for _, invalid := range []string{"missing", "download", "sleep", "prepare_download", "multiple", "permission"} {
		p := input(node("normalize", "void", node("input", "string")))
		switch invalid {
		case "multiple":
			p.Functions = append(p.Functions, ir.Function{Method: api.NormalizeURL, Body: p.Functions[0].Body})
			p.Manifest.Methods = append(p.Manifest.Methods, api.NormalizeURL)
		case "prepare_download":
			p.Functions[0].Method = api.PrepareDownload
			p.Manifest.Methods[0] = api.PrepareDownload
		case "permission":
			p.Manifest.Permissions.Features = []string{"sleep"}
		default:
			p.Functions[0].Body[0].Op = invalid
		}
		data, err := json.Marshal(p)
		if err != nil || validate(data) == nil || p.Validate() == nil {
			t.Fatal("invalid observation accepted", invalid, err)
		}
	}
}
