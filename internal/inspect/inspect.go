// Package inspect builds non-transferring metadata, redirect and availability checks.
package inspect

import (
	"context"
	_ "embed"
	"net/url"
	"slices"
	"strconv"
	"strings"

	backend "github.com/geekjapan/JD-2J/compiler/wasm"
	"github.com/geekjapan/JD-2J/internal/broker"
	"github.com/geekjapan/JD-2J/internal/filename"
	"github.com/geekjapan/JD-2J/internal/network"
	"github.com/geekjapan/JD-2J/internal/observation"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	ir "github.com/geekjapan/JD-2J/pkg/pluginir"
	"github.com/geekjapan/JD-2J/runtime/dsl"
	"github.com/geekjapan/JD-2J/runtime/wasm"
)

//go:embed inspect.go
var source []byte

type Check struct {
	Method       api.Method     `json:"method"`
	URL          string         `json:"url"`
	OutputOrigin string         `json:"output_origin,omitempty"`
	File         *File          `json:"file,omitempty"`
	Replay       *broker.Replay `json:"replay,omitempty"`
}

type File struct {
	Base         string `json:"base"`
	Group        string `json:"group"`
	Object       string `json:"object"`
	Version      string `json:"version"`
	Name         string `json:"name"`
	Size         *int64 `json:"size,omitempty"`
	PreviousName string `json:"previous_name,omitempty"`
	PreviousSize *int64 `json:"previous_size,omitempty"`
}

type Report struct {
	broker.Observation
	Replay          bool `json:"replay"`
	TransferAllowed bool `json:"transfer_allowed"`
}

func node(op, kind string, args ...ir.Node) ir.Node {
	return ir.Node{At: ir.Position{Line: 1, Column: 1}, Op: op, Type: kind, Args: args}
}

func literal(kind, value string) ir.Node {
	if kind == "text" {
		return ir.Node{At: ir.Position{Line: 1, Column: 1}, Op: kind, Type: "string", Text: value}
	}
	v := node(kind, kind)
	v.Text = value
	return v
}

func when(test, command ir.Node) ir.Node {
	n := node("if", "void", test)
	n.Body = []ir.Node{command}
	return n
}

func status(code int) ir.Node {
	return node("eq", "bool", node("http.status", "i32"), literal("i32", strconv.Itoa(code)))
}

func (c Check) metadata(input *url.URL) ([]ir.Node, string, error) {
	f := c.File
	dest, err := network.Parse(c.OutputOrigin)
	if err != nil || dest.Scheme != input.Scheme || network.Origin(dest) != c.OutputOrigin || f == nil {
		return nil, "", api.Invalid
	}
	input.Host = dest.Host
	body := []ir.Node{node("normalize", "void", literal("text", input.String()))}
	base, err := network.Parse(f.Base)
	if err != nil || base.Scheme != "https" || strings.ContainsAny(f.Base, "?#\\") || base.RawPath != "" || strings.Contains(base.Path, "\\") {
		return nil, "", api.Invalid
	}
	segments := strings.Split(base.Path, "/")
	if strings.Contains(base.Path, "//") || slices.Contains(segments, ".") || slices.Contains(segments, "..") {
		return nil, "", api.Invalid
	}
	parts := []string{f.Group, f.Object, f.Version}
	for _, part := range parts {
		if len(part) > 256 || part == "." || part == ".." || url.PathEscape(part) != part || strings.ContainsAny(part, ";?&=:@+$") {
			return nil, "", api.Invalid
		}
	}
	name, size := f.Name, f.Size
	if f.PreviousName != "" {
		name = f.PreviousName
	}
	if f.PreviousSize != nil {
		size = f.PreviousSize
	}
	if slices.Contains(parts, "") {
		if (name != "" && !filename.Valid(name)) || (size != nil && *size < 0) {
			return nil, "", api.Invalid
		}
		return append(body, node("not.found", "void")), "", nil
	}
	candidate := base.JoinPath(parts...).String()
	if candidate != strings.TrimSuffix(base.String(), "/")+"/"+strings.Join(parts, "/") {
		return nil, "", api.Invalid
	}
	if _, err = network.Parse(candidate); err != nil {
		return nil, "", api.Invalid
	}
	if size == nil {
		return nil, "", api.Invalid
	}
	return append(body, node("filename", "void", literal("text", name)),
		node("size", "void", literal("i64", strconv.FormatInt(*size, 10)))), candidate, nil
}

func (c Check) program(input *url.URL) (ir.Program, string, error) {
	origin := network.Origin(input)
	m := api.Manifest{
		Schema: api.Version, API: api.Version, ID: "inspect-" + string(c.Method), Version: "1.0.0", Runtime: "dsl", Kind: "crawler",
		Pattern: "https?://.+", Methods: []api.Method{c.Method},
		Permissions: api.Permissions{Origins: []string{origin}, Features: []string{"http", "session"}},
		Limits:      api.Limits{Millis: 10000, MemoryBytes: 8 << 20, Steps: 256, Requests: 1, ResponseBytes: 1 << 20},
		Source:      api.Source{Repository: "local", Revision: "1", File: "internal/inspect/inspect.go", SHA256: api.Sum(source), License: "LicenseRef-Project", Copyright: "JD-2J contributors"},
	}
	if c.OutputOrigin != "" && c.OutputOrigin != origin {
		m.Permissions.Origins = append(m.Permissions.Origins, c.OutputOrigin)
		slices.Sort(m.Permissions.Origins)
	}
	if c.File != nil && c.Method != api.FetchMetadata {
		return ir.Program{}, "", api.Invalid
	}
	var body []ir.Node
	var candidate string
	get := node("http.session.inspect", "void", node("input", "string"))
	missing := node("not.found", "void")
	unsupported := node("fail", "void")
	unsupported.Name = "unsupported"
	switch c.Method {
	case api.FetchMetadata:
		m.Kind = "hoster"
		m.Permissions.Features = []string{"metadata"}
		m.Limits.Requests = 0
		var err error
		body, candidate, err = c.metadata(input)
		if err != nil {
			return ir.Program{}, "", err
		}
	case api.CrawlLinks:
		m.Permissions.Features = []string{"http", "links", "session"}
		location := node("http.location", "string")
		redirect := when(status(302), when(node("eq", "bool", location, literal("text", "")), missing))
		redirect.Body = append(redirect.Body, node("link", "void", location))
		redirect.Else = []ir.Node{unsupported}
		body = []ir.Node{get, when(status(404), missing), when(status(200), missing), redirect}
	case api.CheckAvailability:
		m.Kind = "hoster"
		if c.OutputOrigin != "" {
			return ir.Program{}, "", api.Invalid
		}
		m.Limits.Requests = 4
		get.Op = "http.session.follow"
		ok := when(status(200), node("return", "void"))
		ok.Else = []ir.Node{unsupported}
		body = []ir.Node{get, when(status(429), node("temporary", "void", literal("i64", "3600000"))), ok}
	default:
		return ir.Program{}, "", api.Unsupported
	}
	return ir.Program{Schema: ir.InspectionVersion, Manifest: m, Functions: []ir.Function{{Method: c.Method, Body: body}}}, candidate, nil
}

func load(program ir.Program, runtime string) (api.Plugin, error) {
	switch runtime {
	case "dsl":
		text, err := dsl.Encode(program)
		if err != nil {
			return nil, err
		}
		return dsl.LoadInspection(text)
	case "wasm":
		raw, err := program.Canonical()
		if err != nil {
			return nil, err
		}
		code, err := backend.Compile(raw)
		if err != nil {
			return nil, err
		}
		return wasm.LoadInspection(code)
	}
	return nil, api.Unsupported
}

// Run only permits network I/O when the caller separately authorizes the exact input origin.
func Run(ctx context.Context, c Check, runtime, liveOrigin string) (Report, error) {
	var out Report
	u, err := network.Parse(c.URL)
	if err != nil || strings.ContainsAny(c.URL, "?#") {
		return out, api.Denied
	}
	if liveOrigin != "" {
		if c.Method == api.FetchMetadata || c.Replay != nil || liveOrigin != network.Origin(u) {
			return out, api.Denied
		}
	} else if c.Replay == nil && c.Method != api.FetchMetadata {
		return out, api.Denied
	}
	program, candidate, err := c.program(u)
	if err != nil {
		return out, err
	}
	p, err := load(program, runtime)
	if err != nil {
		return out, err
	}
	req := api.Request{API: api.Version, Method: c.Method, URL: c.URL}
	if c.Replay != nil {
		out.Observation, err = broker.Inspect(ctx, p, req, observation.Input{}, *c.Replay)
		out.Replay = true
	} else {
		m := p.Manifest()
		grant := api.Grant{Pinned: m.Digest(), User: m.Permissions, System: m.Permissions, Limits: m.Limits}
		out.Result, err = broker.Execute(ctx, p, req, func() api.Grant { return grant })
	}
	if err != nil {
		return Report{}, err
	}
	if out.Result.Plan != nil {
		return Report{}, api.Denied
	}
	out.Follow = c.Method == api.CheckAvailability
	out.Available = c.Method != api.CrawlLinks && out.Result.Status == "ok"
	if c.Method == api.FetchMetadata {
		out.Exclusive = true
		if out.Available {
			out.Follow = true
			out.Candidate = candidate
		}
	}
	return out, nil
}
