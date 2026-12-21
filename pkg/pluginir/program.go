// Package pluginir defines a closed, typed representation for portable plugin programs.
package pluginir

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"unicode/utf8"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

const Version = "1.0"
const ObservationVersion = "1.1"
const InspectionVersion = "1.2"
const FeatureVersion = "1.3"

type Program struct {
	Schema    string       `json:"schema"`
	Manifest  api.Manifest `json:"manifest"`
	Functions []Function   `json:"functions"`
}
type Function struct {
	Method api.Method `json:"method"`
	Body   []Node     `json:"body"`
}
type Position struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}
type Node struct {
	At    Position `json:"at"`
	Op    string   `json:"op"`
	Type  string   `json:"type"`
	Name  string   `json:"name,omitempty"`
	Text  string   `json:"text,omitempty"`
	Args  []Node   `json:"args,omitempty"`
	Body  []Node   `json:"body,omitempty"`
	Else  []Node   `json:"else,omitempty"`
	Count int      `json:"count,omitempty"`
}

type Diagnostic struct {
	At   Position
	Code api.Fault
}

func (d *Diagnostic) Error() string { return fmt.Sprintf("%d:%d %s", d.At.Line, d.At.Column, d.Code) }
func (d *Diagnostic) Unwrap() error { return d.Code }

type signature struct {
	result  string
	args    []string
	feature string
}

var ops = map[string]signature{
	"text":             {"string", nil, ""},
	"bool":             {"bool", nil, ""},
	"i32":              {"i32", nil, ""},
	"i64":              {"i64", nil, ""},
	"input":            {"string", nil, ""},
	"concat":           {"string", []string{"string", "string"}, ""},
	"replace":          {"string", []string{"string", "string", "string"}, ""},
	"resolve":          {"string", []string{"string", "string"}, ""},
	"or":               {"bool", []string{"bool", "bool"}, ""},
	"http.get":         {"string", []string{"string"}, "http"},
	"http.session.get": {"string", []string{"string"}, "session"},
	"http.status":      {"i32", nil, "http"},
	"http.location":    {"string", nil, "http"},
	"regex":            {"string", []string{"string", "string"}, ""},
	"html.attr":        {"string", []string{"string", "string", "string"}, ""},
	"json.string":      {"string", []string{"string", "string"}, ""},
	"link":             {"void", []string{"string"}, "links"},
	"filename":         {"void", []string{"string"}, "metadata"},
	"size":             {"void", []string{"i64"}, "metadata"},
	"download":         {"void", []string{"string", "string"}, "download"},
	"sleep":            {"void", []string{"i64"}, "sleep"},
	"return":           {"void", nil, ""},
}

var observationOps = map[string]signature{
	"property.text": {"optional", []string{"string"}, "metadata"},
	"property.long": {"i64", []string{"string", "i64"}, "metadata"},
	"previous.name": {"optional", nil, "metadata"},
	"previous.size": {"i64", nil, "metadata"},
	"is.null":       {"bool", []string{"optional"}, ""},
	"required":      {"string", []string{"optional"}, ""},
	"render":        {"string", []string{"optional"}, ""},
	"widen":         {"i64", []string{"i32"}, ""},
	"normalized":    {"string", nil, ""},
	"normalize":     {"void", []string{"string"}, ""},
	"exclusive":     {"void", nil, "session"},
	"follow":        {"void", []string{"bool"}, "session"},
	"visit":         {"void", []string{"string"}, "session"},
	"redirect":      {"optional", nil, "http"},
	"candidate":     {"void", []string{"string"}, "metadata"},
	"available":     {"void", nil, "metadata"},
	"not.found":     {"void", nil, ""},
	"temporary":     {"void", []string{"i64"}, ""},
}

var featureOps = map[string]signature{
	"java.trim":        {"string", []string{"string"}, ""},
	"observe.npe":      {"void", nil, ""},
	"capture":          {"optional", []string{"string", "string", "i32"}, ""},
	"find":             {"bool", []string{"string", "string"}, ""},
	"observe.text":     {"void", []string{"string"}, ""},
	"observe.optional": {"void", []string{"optional"}, ""},
	"observe.bool":     {"void", []string{"bool"}, ""},
	"observe.i32":      {"void", []string{"i32"}, ""},
	"observe.null":     {"void", nil, ""},
	"observe.defect":   {"void", nil, ""},
}

func (p Program) Validate() error {
	if p.Schema != Version && p.Schema != ObservationVersion && p.Schema != InspectionVersion && p.Schema != FeatureVersion {
		return api.UnknownVersion
	}
	if err := p.Manifest.Validate(); err != nil {
		return err
	}
	if len(p.Functions) != len(p.Manifest.Methods) {
		return api.Invalid
	}
	v := validator{features: p.Manifest.Permissions.Features, schema: p.Schema}
	if p.Schema != Version {
		for _, f := range v.features {
			if !slices.Contains([]string{"metadata", "links", "session", "http"}, f) {
				return api.Denied
			}
		}
		if len(p.Manifest.Methods) != 1 || len(p.Manifest.Dependencies) != 0 || !slices.Contains([]api.Method{api.NormalizeURL, api.FetchMetadata, api.CrawlLinks, api.CheckAvailability}, p.Manifest.Methods[0]) {
			return api.Unsupported
		}
		if p.Schema == InspectionVersion {
			method := p.Manifest.Methods[0]
			kind := "hoster"
			if method == api.CrawlLinks {
				kind = "crawler"
			}
			if method == api.NormalizeURL || p.Manifest.Kind != kind {
				return api.Unsupported
			}
			if method != api.FetchMetadata && slices.Contains(v.features, "metadata") ||
				method != api.CrawlLinks && slices.Contains(v.features, "links") {
				return api.Denied
			}
		}
	}
	for i, f := range p.Functions {
		if f.Method != p.Manifest.Methods[i] || len(f.Body) == 0 {
			return api.Invalid
		}
		if err := v.block(f.Body, map[string]string{}, 0); err != nil {
			return err
		}
	}
	return nil
}

type validator struct {
	features []string
	schema   string
	nodes    int
}

func (v *validator) block(body []Node, env map[string]string, depth int) error {
	env = maps.Clone(env)
	for i, n := range body {
		if err := v.node(n, env, depth, true); err != nil {
			return err
		}
		if (n.Op == "return" || n.Op == "fail" || n.Op == "not.found" || n.Op == "temporary") && i != len(body)-1 {
			return &Diagnostic{body[i+1].At, api.Invalid}
		}
	}
	return nil
}

func (v *validator) node(n Node, env map[string]string, depth int, statement bool) error {
	v.nodes++
	bad := &Diagnostic{n.At, api.Invalid}
	if depth > 32 || v.nodes > 4096 || len(n.Text) > 65536 || len(n.Args) > 8 {
		return &Diagnostic{n.At, api.Limit}
	}
	if n.At.Line < 1 || n.At.Line > 1<<30 || n.At.Column < 1 || n.At.Column > 1<<30 || !utf8.ValidString(n.Text) || statement != (n.Type == "void") {
		return bad
	}
	if n.Name != "" && n.Op != "let" && n.Op != "set" && n.Op != "var" && n.Op != "fail" {
		return bad
	}
	if n.Text != "" && n.Op != "text" && n.Op != "bool" && n.Op != "i32" && n.Op != "i64" {
		return bad
	}
	if len(n.Body) > 0 && n.Op != "if" && n.Op != "repeat" || len(n.Else) > 0 && n.Op != "if" || n.Count != 0 && n.Op != "repeat" {
		return bad
	}
	for _, a := range n.Args {
		if err := v.node(a, env, depth+1, false); err != nil {
			return err
		}
	}
	switch n.Op {
	case "let", "set":
		if !statement || !api.Identifier(n.Name) || len(n.Args) != 1 {
			return bad
		}
		existing, bound := env[n.Name]
		if n.Op == "let" && bound || n.Op == "set" && (!bound || existing != n.Args[0].Type) {
			return bad
		}
		env[n.Name] = n.Args[0].Type
	case "var":
		if !api.Identifier(n.Name) || env[n.Name] == "" || env[n.Name] != n.Type || len(n.Args) != 0 {
			return bad
		}
	case "if", "repeat":
		if !statement || len(n.Body) == 0 {
			return bad
		}
		if n.Op == "if" && (len(n.Args) != 1 || n.Args[0].Type != "bool") {
			return bad
		}
		if n.Op == "repeat" && (n.Count < 1 || n.Count > 256 || len(n.Args) != 0) {
			return bad
		}
		if err := v.block(n.Body, env, depth+1); err != nil {
			return err
		}
		return v.block(n.Else, env, depth+1)
	case "fail":
		if !statement || len(n.Args) != 0 || !slices.Contains([]string{"invalid", "unsupported", "denied", "unavailable", "retry_unsafe"}, n.Name) {
			return bad
		}
	case "eq", "multiply":
		if len(n.Args) != 2 {
			return bad
		}
		a, b := n.Args[0].Type, n.Args[1].Type
		if n.Op == "eq" {
			if a != b || n.Type != "bool" {
				return bad
			}
		} else {
			if (a != "i32" && a != "i64") || (b != "i32" && b != "i64") {
				return bad
			}
			want := "i32"
			if a == "i64" || b == "i64" {
				want = "i64"
			}
			if n.Type != want {
				return bad
			}
		}
	default:
		sig, ok := ops[n.Op]
		if !ok && v.schema == FeatureVersion {
			sig, ok = featureOps[n.Op]
		}
		if !ok && (v.schema == ObservationVersion || v.schema == FeatureVersion) {
			sig, ok = observationOps[n.Op]
		}
		if !ok && v.schema == InspectionVersion {
			switch n.Op {
			case "http.session.inspect", "http.session.follow":
				sig, ok = signature{"void", []string{"string"}, "session"}, true
			case "temporary", "not.found":
				sig, ok = observationOps[n.Op]
			case "normalize":
				sig, ok = signature{"void", []string{"string"}, "metadata"}, true
			}
		}
		if !ok {
			return &Diagnostic{n.At, api.Unsupported}
		}
		if sig.result != n.Type || len(sig.args) != len(n.Args) {
			return bad
		}
		for i, kind := range sig.args {
			if n.Args[i].Type != kind {
				return bad
			}
		}
		fetch := slices.Contains([]string{"http.session.get", "http.session.inspect", "http.session.follow", "visit"}, n.Op)
		if sig.feature != "" && !slices.Contains(v.features, sig.feature) || fetch && !slices.Contains(v.features, "http") {
			return &Diagnostic{n.At, api.Denied}
		}
		switch n.Op {
		case "i32", "i64":
			bits := 32
			if n.Op == "i64" {
				bits = 64
			}
			i, err := strconv.ParseInt(n.Text, 10, bits)
			if err != nil || strconv.FormatInt(i, 10) != n.Text {
				return bad
			}
		case "bool":
			if n.Text != "true" && n.Text != "false" {
				return bad
			}
		case "observe.i32":
			if n.Args[0].Op != "i32" {
				return bad
			}
		case "regex", "find", "capture":
			if n.Args[1].Op != "text" || len(n.Args[1].Text) > 1024 {
				return bad
			}
			re, err := regexp.Compile(n.Args[1].Text)
			if err != nil && (n.Op == "capture" || n.Op == "find") {
				return &Diagnostic{n.Args[1].At, api.Unsupported}
			}
			if err != nil || n.Op == "regex" && re.NumSubexp() != 1 || n.Op != "regex" && re.NumSubexp() > 16 {
				return bad
			}
			if n.Op == "capture" {
				idx, err := strconv.Atoi(n.Args[2].Text)
				if n.Args[2].Op != "i32" || err != nil || idx < 0 || idx >= re.NumSubexp() {
					return bad
				}
			}
		case "replace":
			if n.Args[1].Op != "text" || n.Args[1].Text == "" {
				return bad
			}
		}
	}
	return nil
}

func (p Program) Canonical() ([]byte, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	b, err := json.Marshal(p)
	if err != nil || len(b) > api.MaxDocument {
		return nil, api.Limit
	}
	return b, nil
}

func Parse(data []byte) (Program, error) {
	p, err := api.Decode[Program](data)
	if err != nil {
		return Program{}, err
	}
	if err = p.Validate(); err != nil {
		return Program{}, err
	}
	return p, nil
}
