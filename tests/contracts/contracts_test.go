package contracts

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/bufbuild/protocompile"
	schema "github.com/santhosh-tekuri/jsonschema/v6"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/dynamicpb"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	ir "github.com/geekjapan/JD-2J/pkg/pluginir"
	"github.com/geekjapan/JD-2J/pkg/protocol"
	"github.com/geekjapan/JD-2J/runtime/dsl"
)

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", path))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func sample(t *testing.T) ir.Program {
	t.Helper()
	p, err := dsl.Parse(read(t, "plugins/examples/direct.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if api.Sum(read(t, "plugins/examples/recipe.md")) != p.Manifest.Source.SHA256 {
		t.Fatal("wrong source identity")
	}
	return p
}

func TestRoundTrip(t *testing.T) {
	p := sample(t)
	original, err := p.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	for range 10 {
		y, err := dsl.Encode(p)
		if err != nil {
			t.Fatal(err)
		}
		q, err := dsl.Parse(y)
		if err != nil {
			t.Fatal(err)
		}
		b, err := q.Canonical()
		if err != nil || !bytes.Equal(b, original) {
			t.Fatal("YAML round trip changed contract", err)
		}
		p, err = ir.Parse(b)
		if err != nil || !reflect.DeepEqual(p, q) {
			t.Fatal("IR changed", err)
		}
		if p.Functions[0].Body[0].Args[1].At != (ir.Position{Line: 3, Column: 64}) {
			t.Fatal("lost source mapping")
		}
	}
}

func TestDiagnostics(t *testing.T) {
	cases := []struct {
		name   string
		change func(*ir.Node)
		code   api.Fault
	}{
		{"unknown", func(n *ir.Node) { n.Op = "unrecognized" }, api.Unsupported},
		{"scope", func(n *ir.Node) { n.Args[0].Op = "var"; n.Args[0].Name = "absent" }, api.Invalid},
		{"arity", func(n *ir.Node) { n.Args = nil }, api.Invalid},
		{"type", func(n *ir.Node) { n.Args[1].Type = "bool" }, api.Invalid},
		{"position", func(n *ir.Node) { n.At.Line = 0 }, api.Invalid},
		{"permission", func(n *ir.Node) { n.Op = "link"; n.Args = n.Args[:1] }, api.Denied},
		{"unbounded", func(n *ir.Node) { *n = ir.Node{At: n.At, Type: "void", Op: "repeat", Body: []ir.Node{*n}} }, api.Invalid},
		{"overflow", func(n *ir.Node) { n.Args[1].Type = "i64"; n.Args[1].Op = "i64"; n.Args[1].Text = "9223372036854775808" }, api.Invalid},
		{"depth", func(n *ir.Node) {
			for range 35 {
				*n = ir.Node{At: n.At, Op: "repeat", Type: "void", Count: 1, Body: []ir.Node{*n}}
			}
		}, api.Limit},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := sample(t)
			c.change(&p.Functions[0].Body[0])
			b, _ := json.Marshal(p)
			_, err := ir.Parse(b)
			var d *ir.Diagnostic
			if !errors.Is(err, c.code) || !errors.As(err, &d) || d.At.Line != 3 && c.name != "position" {
				t.Fatalf("wrong diagnostic %v", err)
			}
		})
	}
}

func TestRejectText(t *testing.T) {
	source := string(read(t, "plugins/examples/direct.yaml"))
	invalid := []string{
		source + "---\n{}\n", source + "schema: other\n",
		strings.Replace(source, `schema: "1.0"`, `schema: "2.0"`, 1),
		strings.Replace(source, "steps: 32", "steps: 0x20", 1),
		strings.Replace(source, "steps: 32", "steps: !!int 32", 1),
		strings.Replace(source, "steps: 32", "Steps: 32", 1),
		strings.Replace(source, "steps: 32", "steps: &q 32", 1),
		strings.Replace(source, "steps: 32", "steps: 32.0", 1),
		strings.Replace(source, "steps: 32", "steps: 32\n    requests: 1", 1),
		strings.Replace(source, "[download]", "[download, exec]", 1),
		strings.Replace(source, "sample.bin", "2026-12-19", 1),
		strings.Replace(source, "sample.bin", "!custom x", 1),
		strings.Replace(source, "sample.bin", "null", 1),
		source + "unknown: yes\n", strings.Repeat("x", api.MaxDocument+1),
	}
	for i, v := range invalid {
		if _, err := dsl.Parse([]byte(v)); err == nil {
			t.Errorf("accepted invalid DSL %d", i)
		}
	}
}

func TestSchemas(t *testing.T) {
	p := sample(t)
	fixtures := map[string]any{
		"permissions":     p.Manifest.Permissions,
		"plugin-manifest": p.Manifest,
		"plugin-ir":       p,
		"dsl":             p,
		"download-plan":   api.Plan{API: api.Version, Method: "GET", URL: "https://files.example/item/a", Name: "a", Connections: 1, ExpiresMS: 1, Retryable: true},
	}
	compiler := schema.NewCompiler()
	urls := map[string]string{}
	for name := range fixtures {
		url := "https://jd-2j.invalid/schemas/" + name + "/1.0.json"
		data := read(t, "schemas/"+name+"/1.0.json")
		obj, err := schema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if err = compiler.AddResource(url, obj); err != nil {
			t.Fatal(err)
		}
		urls[name] = url
	}
	for name, data := range fixtures {
		compiled, err := compiler.Compile(urls[name])
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(data)
		obj, err := schema.UnmarshalJSON(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		if err = compiled.Validate(obj); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		changed := obj.(map[string]any)
		changed["unreviewed"] = true
		if compiled.Validate(changed) == nil {
			t.Error("unknown field accepted", name)
		}
		delete(changed, "unreviewed")
		if name == "plugin-ir" || name == "dsl" {
			changed["functions"].([]any)[0].(map[string]any)["body"].([]any)[0].(map[string]any)["op"] = "external"
			if compiled.Validate(changed) == nil {
				t.Error("unknown instruction accepted", name)
			}
		}
	}
}

func TestProtobuf(t *testing.T) {
	c := protocompile.Compiler{Resolver: &protocompile.SourceResolver{ImportPaths: []string{"../../api/protobuf"}}}
	files, err := c.Compile(t.Context(), "frame.proto")
	if err != nil {
		t.Fatal(err)
	}
	d := files[0].Messages().ByName("Frame")
	p := sample(t)
	input, err := p.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	f := protocol.Frame{Version: 1, RequestID: "test", Kind: "ir", JSON: input}
	b, err := f.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	msg := dynamicpb.NewMessage(d)
	if err = proto.Unmarshal(b, msg); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(msg.Get(d.Fields().ByName("canonical_json")).Bytes(), input) || len(msg.GetUnknown()) != 0 {
		t.Fatal("descriptor mismatch")
	}
	generated, err := proto.MarshalOptions{Deterministic: true}.Marshal(msg)
	if err != nil || !bytes.Equal(generated, b) {
		t.Fatal("protobuf mismatch")
	}
	out, err := protocol.Parse(generated)
	if err != nil || !reflect.DeepEqual(out, f) {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{append(bytes.Clone(b), 8, 1), append(bytes.Clone(b), 48, 1), b[:len(b)-1], append([]byte{8, 2}, b[2:]...), nil} {
		if _, err := protocol.Parse(bad); err == nil {
			t.Fatal("corrupt frame accepted")
		}
	}
	f.JSON = bytes.Replace(input, []byte(`"op":"download"`), []byte(`"op":"external"`), 1)
	if _, err = f.Marshal(); !errors.Is(err, api.Unsupported) {
		t.Fatal("unknown instruction sent")
	}
}

func FuzzContracts(f *testing.F) {
	sample, err := os.ReadFile("../../plugins/examples/direct.yaml")
	if err != nil {
		f.Fatal(err)
	}
	f.Add(sample)
	p, err := dsl.Parse(sample)
	if err != nil {
		f.Fatal(err)
	}
	canonical, err := p.Canonical()
	if err != nil {
		f.Fatal(err)
	}
	f.Add(canonical)
	framed, err := (protocol.Frame{Version: 1, RequestID: "demo", Kind: "ir", JSON: canonical}).Marshal()
	if err != nil {
		f.Fatal(err)
	}
	f.Add(framed)
	f.Add([]byte("schema: '1.0'"))
	f.Add([]byte("null"))
	f.Fuzz(func(t *testing.T, b []byte) {
		if p, err := dsl.Parse(b); err == nil {
			data, err := p.Canonical()
			if err != nil {
				t.Fatal(err)
			}
			if _, err = ir.Parse(data); err != nil {
				t.Fatal(err)
			}
		}
		if frame, err := protocol.Parse(b); err == nil {
			round, err := frame.Marshal()
			if err != nil || !bytes.Equal(b, round) {
				t.Fatal("undetected frame change")
			}
		}
	})
}
