package dsl

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/geekjapan/JD-2J/internal/filename"
	"github.com/geekjapan/JD-2J/internal/observation"
	"github.com/geekjapan/JD-2J/internal/quota"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	ir "github.com/geekjapan/JD-2J/pkg/pluginir"
)

type program struct{ p ir.Program }

// Load keeps the validated program private. Invoke it through the Core broker or sdk.Execute.
func Load(data []byte) (api.Plugin, error) {
	p, err := Parse(data)
	if err != nil {
		return nil, err
	}
	if p.Schema != ir.Version {
		return nil, api.UnknownVersion
	}
	if p.Manifest.Runtime != "dsl" || len(p.Manifest.Dependencies) != 0 {
		return nil, api.Unsupported
	}
	for _, method := range p.Manifest.Methods {
		switch method {
		case api.PrepareDownload, api.FetchMetadata:
		case api.CrawlLinks:
			if p.Manifest.Kind != "crawler" {
				return nil, api.Denied
			}
		default:
			return nil, api.Unsupported
		}
	}
	return program{p}, nil
}

func LoadObservation(data []byte) (api.Plugin, error) {
	p, err := Parse(data)
	if err != nil {
		return nil, err
	}
	if p.Schema != ir.ObservationVersion {
		return nil, api.UnknownVersion
	}
	if p.Manifest.Runtime != "dsl" {
		return nil, api.Unsupported
	}
	return program{p}, nil
}

func (p program) Manifest() api.Manifest {
	m := p.p.Manifest
	m.Permissions.Origins = slices.Clone(m.Permissions.Origins)
	m.Permissions.Features = slices.Clone(m.Permissions.Features)
	m.Methods = slices.Clone(m.Methods)
	return m
}

type value struct {
	s       string
	n       int64
	missing bool
}

func boolean(b bool) value {
	if b {
		return value{n: 1}
	}
	return value{}
}

type execution struct {
	ctx      context.Context
	host     api.Host
	input    string
	steps    int
	memory   *quota.Memory
	vars     map[string]value
	status   int
	location string
	out      api.Result
	done     bool
	trace    *observation.State
}

func (p program) Invoke(ctx context.Context, r api.Request, h api.Host) (api.Result, error) {
	for _, fn := range p.p.Functions {
		if fn.Method != r.Method {
			continue
		}
		e := execution{ctx: ctx, host: h, input: r.URL, vars: map[string]value{}, steps: p.p.Manifest.Limits.Steps, memory: quota.For(ctx, p.p.Manifest.Limits.MemoryBytes), out: api.Result{API: api.Version}}
		if p.p.Schema == ir.ObservationVersion {
			e.trace = observation.Get(ctx)
			if e.trace == nil {
				return api.Result{}, api.Denied
			}
			e.out = e.trace.Start(r)
		}
		if err := e.block(fn.Body); err != nil {
			return api.Result{}, err
		}
		if e.trace != nil {
			return e.out, nil
		}
		if r.Method == api.PrepareDownload && e.out.Plan == nil || r.Method == api.FetchMetadata && e.out.Metadata == nil {
			return api.Result{}, api.Invalid
		}
		return e.out, nil
	}
	return api.Result{}, api.Unsupported
}

func (e *execution) block(nodes []ir.Node) error {
	for _, n := range nodes {
		if _, err := e.eval(n); err != nil {
			return err
		}
		if e.done {
			return nil
		}
	}
	// The verifier forbids shadowing. Only block-local declarations go out of scope.
	for _, n := range nodes {
		if n.Op == "let" {
			delete(e.vars, n.Name)
		}
	}
	return nil
}

func (e *execution) eval(n ir.Node) (value, error) {
	var zero value
	if e.ctx.Err() != nil {
		return zero, e.ctx.Err()
	}
	e.steps--
	if e.steps < 0 || !e.memory.Charge(32) {
		return zero, api.Limit
	}
	var a [3]value
	for i, arg := range n.Args {
		if n.Op == "or" && i == 1 && a[0].n != 0 {
			return boolean(true), nil
		}
		v, err := e.eval(arg)
		if err != nil {
			return zero, err
		}
		a[i] = v
	}
	if e.ctx.Err() != nil {
		return zero, e.ctx.Err()
	}
	x, y, z := a[0].s, a[1].s, a[2].s
	var s string
	switch n.Op {
	case "let", "set":
		e.vars[n.Name] = a[0]
	case "var":
		s = e.vars[n.Name].s
		if n.Type != "string" && n.Type != "optional" || e.vars[n.Name].missing {
			return e.vars[n.Name], nil
		}
	case "text":
		s = n.Text
	case "bool":
		return boolean(n.Text == "true"), nil
	case "i32", "i64":
		v, err := strconv.ParseInt(n.Text, 10, 64)
		return value{n: v}, err
	case "input":
		s = e.input
	case "eq":
		return boolean(a[0] == a[1]), nil
	case "or":
		return a[1], nil
	case "multiply":
		v := a[0].n * a[1].n
		if n.Type == "i32" {
			v = int64(int32(v))
		}
		return value{n: v}, nil
	case "concat":
		if len(x)+len(y) > e.memory.Left() {
			return zero, api.Limit
		}
		s = x + y
	case "replace":
		if int64(len(x))+int64(strings.Count(x, y))*int64(len(z)-len(y)) > int64(e.memory.Left()) {
			return zero, api.Limit
		}
		s = strings.ReplaceAll(x, y, z)
	case "resolve":
		if len(x) > 8192 || len(y) > 8192 {
			return zero, api.Limit
		}
		base, err := url.Parse(x)
		if err != nil || !base.IsAbs() {
			return zero, api.Invalid
		}
		u, err := base.Parse(y)
		if err != nil {
			return zero, api.Invalid
		}
		s = u.String()
	case "if":
		if a[0].n != 0 {
			return zero, e.block(n.Body)
		}
		return zero, e.block(n.Else)
	case "repeat":
		for i := 0; i < n.Count && !e.done; i++ {
			if err := e.block(n.Body); err != nil {
				return zero, err
			}
		}
	case "http.get", "http.session.get":
		res, err := e.host.Fetch(e.ctx, api.Fetch{URL: x, Method: "GET", Session: n.Op == "http.session.get"})
		if err != nil {
			return zero, err
		}
		if !e.memory.Charge(len(res.Location)) || len(res.Body) > e.memory.Left() {
			return zero, api.Limit
		}
		if res.Status < 100 || res.Status > 599 || !utf8.Valid(res.Body) || !utf8.ValidString(res.Location) {
			return zero, api.Invalid
		}
		e.status, e.location = res.Status, res.Location
		s = string(res.Body)
	case "http.status", "http.location":
		if e.status == 0 {
			return zero, api.Invalid
		}
		if n.Op == "http.status" {
			return value{n: int64(e.status)}, nil
		}
		s = e.location
	case "html.attr", "json.string", "regex":
		var err error
		s, err = extract(n.Op, x, y, z)
		if err != nil {
			return zero, err
		}
	case "link":
		if len(e.out.Links) >= 256 {
			return zero, api.Limit
		}
		e.out.Links = append(e.out.Links, x)
	case "filename", "size":
		if e.out.Metadata == nil {
			e.out.Metadata = &api.Metadata{}
		}
		if n.Op == "filename" {
			if !filename.Valid(x) {
				return zero, api.Invalid
			}
			e.out.Metadata.Name = x
		} else {
			size := a[0].n
			if size < 0 {
				return zero, api.Invalid
			}
			e.out.Metadata.Size = &size
		}
	case "download":
		if e.out.Plan != nil {
			return zero, api.Invalid
		}
		e.out.Plan = api.DirectPlan(x, y, e.host.NowMS())
	case "sleep":
		return zero, e.host.Sleep(e.ctx, a[0].n)
	case "return":
		e.done = true
	case "fail":
		return zero, api.Fault(n.Name)
	default:
		if e.trace == nil {
			return zero, api.Unsupported
		}
		v, err := e.observe(n.Op, a[0], a[1])
		if err != nil {
			return zero, err
		}
		if !e.memory.Charge(len(v.s)) {
			return zero, api.Limit
		}
		return v, nil
	}
	if !e.memory.Charge(len(s)) {
		return zero, api.Limit
	}
	return value{s: s}, nil
}
