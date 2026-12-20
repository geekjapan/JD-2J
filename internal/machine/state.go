// Package machine shares bounded leaf operations between the DSL and WASM backends.
package machine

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

type Value struct {
	S       string
	N       int64
	Missing bool
}

func boolean(b bool) Value {
	if b {
		return Value{N: 1}
	}
	return Value{}
}

type State struct {
	ctx      context.Context
	host     api.Host
	input    string
	steps    int
	memory   *quota.Memory
	status   int
	location string
	out      api.Result
	Done     bool
	trace    *observation.State
}

func Copy(m api.Manifest) api.Manifest {
	m.Permissions.Origins = slices.Clone(m.Permissions.Origins)
	m.Permissions.Features = slices.Clone(m.Permissions.Features)
	m.Methods = slices.Clone(m.Methods)
	m.Dependencies = slices.Clone(m.Dependencies)
	return m
}

func Supported(p ir.Program) error {
	if p.Schema == ir.ObservationVersion || p.Schema == ir.FeatureVersion {
		return nil
	}
	if len(p.Manifest.Dependencies) != 0 {
		return api.Unsupported
	}
	for _, method := range p.Manifest.Methods {
		switch method {
		case api.PrepareDownload, api.FetchMetadata:
		case api.CheckAvailability:
			if p.Schema != ir.InspectionVersion {
				return api.Unsupported
			}
		case api.CrawlLinks:
			if p.Manifest.Kind != "crawler" {
				return api.Denied
			}
		default:
			return api.Unsupported
		}
	}
	return nil
}

func Run(ctx context.Context, m api.Manifest, schema string, r api.Request, h api.Host, run func(*State) error) (api.Result, error) {
	e := State{ctx: ctx, host: h, input: r.URL, steps: m.Limits.Steps, memory: quota.For(ctx, m.Limits.MemoryBytes), out: api.Result{API: api.Version}}
	if schema == ir.InspectionVersion {
		e.out.Status = "ok"
		if r.Method == api.FetchMetadata {
			e.out.Metadata = &api.Metadata{}
		}
	}
	if schema == ir.ObservationVersion || schema == ir.FeatureVersion {
		e.trace = observation.Get(ctx)
		if e.trace == nil {
			return api.Result{}, api.Denied
		}
		e.out = e.trace.Start(r)
	}
	if err := run(&e); err != nil {
		return api.Result{}, err
	}
	if ctx.Err() != nil {
		return api.Result{}, ctx.Err()
	}
	if e.trace != nil {
		return e.out, nil
	}
	if r.Method == api.PrepareDownload && e.out.Plan == nil || r.Method == api.FetchMetadata && e.out.Metadata == nil {
		return api.Result{}, api.Invalid
	}
	return e.out, nil
}

func (e *State) Tick() error {
	if e.ctx.Err() != nil {
		return e.ctx.Err()
	}
	e.steps--
	if e.steps < 0 || !e.memory.Charge(32) {
		return api.Limit
	}
	return nil
}

func (e *State) Apply(n ir.Node, a [3]Value) (Value, error) {
	var zero Value
	if e.ctx.Err() != nil {
		return zero, e.ctx.Err()
	}
	x, y, z := a[0].S, a[1].S, a[2].S
	var s string
	switch n.Op {
	case "var":
		if !e.memory.Charge(len(a[0].S)) {
			return zero, api.Limit
		}
		return a[0], nil
	case "text":
		s = n.Text
	case "bool":
		return boolean(n.Text == "true"), nil
	case "i32", "i64":
		v, err := strconv.ParseInt(n.Text, 10, 64)
		return Value{N: v}, err
	case "input":
		s = e.input
	case "eq":
		return boolean(a[0] == a[1]), nil
	case "or":
		return a[1], nil
	case "multiply":
		v := a[0].N * a[1].N
		if n.Type == "i32" {
			v = int64(int32(v))
		}
		return Value{N: v}, nil
	case "concat":
		if len(x)+len(y) > e.memory.Left() {
			return zero, api.Limit
		}
		s = x + y
	case "java.trim":
		s = strings.TrimFunc(x, func(r rune) bool { return r <= 0x20 })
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
	case "http.get", "http.session.get", "http.session.inspect", "http.session.follow":
		skip := n.Op == "http.session.inspect" || n.Op == "http.session.follow"
		res, err := e.host.Fetch(e.ctx, api.Fetch{
			URL: x, Method: "GET", Session: n.Op != "http.get", Follow: n.Op == "http.session.follow", SkipBody: skip,
		})
		if err != nil {
			return zero, err
		}
		if !e.memory.Charge(len(res.Location)) || len(res.Body) > e.memory.Left() {
			return zero, api.Limit
		}
		if res.Status < 100 || res.Status > 599 || !utf8.ValidString(res.Location) || !skip && !utf8.Valid(res.Body) {
			return zero, api.Invalid
		}
		e.status, e.location = res.Status, res.Location
		if !skip {
			s = string(res.Body)
		}
	case "http.status", "http.location":
		if e.status == 0 {
			return zero, api.Invalid
		}
		if n.Op == "http.status" {
			return Value{N: int64(e.status)}, nil
		}
		s = e.location
	case "find", "capture":
		re, err := boundedPattern(x, y)
		if err != nil {
			return zero, err
		}
		if n.Op == "find" {
			return boolean(re.MatchString(x)), nil
		}
		pairs := re.FindStringSubmatchIndex(x)
		idx := int(2 * (a[2].N + 1))
		if idx < 2 || idx+1 >= len(pairs) || pairs[idx] < 0 {
			return Value{Missing: true}, nil
		}
		s = x[pairs[idx]:pairs[idx+1]]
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
			size := a[0].N
			if size < 0 {
				return zero, api.Invalid
			}
			e.out.Metadata.Size = &size
		}
	case "normalize":
		if x == "" && e.trace == nil {
			return zero, api.Invalid
		}
		e.out.URL = x
	case "temporary", "not.found":
		e.out.Status = "not-found"
		if n.Op == "temporary" {
			if a[0].N < 0 {
				return zero, api.Invalid
			}
			e.out.Status = "temporary"
			e.out.RetryAfterMS = a[0].N
		}
		if e.trace == nil {
			e.out.Links = nil
		}
		e.Done = true
	case "download":
		if e.out.Plan != nil {
			return zero, api.Invalid
		}
		e.out.Plan = api.DirectPlan(x, y, e.host.NowMS())
	case "sleep":
		return zero, e.host.Sleep(e.ctx, a[0].N)
	case "return":
		e.Done = true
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
		if !e.memory.Charge(len(v.S)) {
			return zero, api.Limit
		}
		return v, nil
	}
	if !e.memory.Charge(len(s)) {
		return zero, api.Limit
	}
	return Value{S: s}, nil
}
