package dsl

import (
	"context"

	"github.com/geekjapan/JD-2J/internal/machine"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	ir "github.com/geekjapan/JD-2J/pkg/pluginir"
)

type program struct{ p ir.Program }

// Load keeps the validated program private. Invoke it through the Core broker or sdk.Execute.
func Load(data []byte) (api.Plugin, error)            { return load(data, ir.Version) }
func LoadObservation(data []byte) (api.Plugin, error) { return load(data, ir.ObservationVersion) }
func LoadFeature(data []byte) (api.Plugin, error)     { return load(data, ir.FeatureVersion) }
func LoadInspection(data []byte) (api.Plugin, error)  { return load(data, ir.InspectionVersion) }

func load(data []byte, schema string) (api.Plugin, error) {
	p, err := Parse(data)
	if err != nil {
		return nil, err
	}
	if p.Schema != schema {
		return nil, api.UnknownVersion
	}
	if p.Manifest.Runtime != "dsl" {
		return nil, api.Unsupported
	}
	if err := machine.Supported(p); err != nil {
		return nil, err
	}
	return program{p}, nil
}

func (p program) Manifest() api.Manifest { return machine.Copy(p.p.Manifest) }

type execution struct {
	*machine.State
	vars map[string]machine.Value
}

func (p program) Invoke(ctx context.Context, r api.Request, h api.Host) (api.Result, error) {
	for _, fn := range p.p.Functions {
		if fn.Method != r.Method {
			continue
		}
		return machine.Run(ctx, p.p.Manifest, p.p.Schema, r, h, func(state *machine.State) error {
			e := execution{state, map[string]machine.Value{}}
			return e.block(fn.Body)
		})
	}
	return api.Result{}, api.Unsupported
}

func (e *execution) block(nodes []ir.Node) error {
	for _, n := range nodes {
		if _, err := e.eval(n); err != nil {
			return err
		}
		if e.Done {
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

func (e *execution) eval(n ir.Node) (machine.Value, error) {
	var zero machine.Value
	if err := e.Tick(); err != nil {
		return zero, err
	}
	var a [3]machine.Value
	for i, arg := range n.Args {
		if n.Op == "or" && i == 1 && a[0].N != 0 {
			return a[0], nil
		}
		v, err := e.eval(arg)
		if err != nil {
			return zero, err
		}
		a[i] = v
	}
	switch n.Op {
	case "let", "set":
		e.vars[n.Name] = a[0]
	case "var":
		a[0] = e.vars[n.Name]
		return e.Apply(n, a)
	case "if":
		if a[0].N != 0 {
			return zero, e.block(n.Body)
		}
		return zero, e.block(n.Else)
	case "repeat":
		for i := 0; i < n.Count && !e.Done; i++ {
			if err := e.block(n.Body); err != nil {
				return zero, err
			}
		}
	default:
		return e.Apply(n, a)
	}
	return zero, nil
}
