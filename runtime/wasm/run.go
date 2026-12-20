// Package wasm executes only modules verified against their embedded plugin IR.
package wasm

import (
	"context"
	"slices"
	"time"

	backend "github.com/geekjapan/JD-2J/compiler/wasm"
	"github.com/geekjapan/JD-2J/internal/machine"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	ir "github.com/geekjapan/JD-2J/pkg/pluginir"
	"github.com/tetratelabs/wazero"
	guest "github.com/tetratelabs/wazero/api"
)

type program struct{ image backend.Module }

func Load(data []byte) (api.Plugin, error)            { return load(data, ir.Version) }
func LoadObservation(data []byte) (api.Plugin, error) { return load(data, ir.ObservationVersion) }
func LoadFeature(data []byte) (api.Plugin, error)     { return load(data, ir.FeatureVersion) }
func LoadInspection(data []byte) (api.Plugin, error)  { return load(data, ir.InspectionVersion) }

func load(data []byte, schema string) (api.Plugin, error) {
	m, err := backend.Verify(data)
	if err != nil {
		return nil, err
	}
	if m.Schema != schema {
		return nil, api.UnknownVersion
	}
	return program{m}, nil
}

func (p program) Manifest() api.Manifest { return machine.Copy(p.image.Manifest) }

func (p program) Invoke(ctx context.Context, r api.Request, h api.Host) (api.Result, error) {
	m := p.image.Manifest
	if !slices.Contains(m.Methods, r.Method) {
		return api.Result{}, api.Unsupported
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(m.Limits.Millis)*time.Millisecond)
	defer cancel()
	return machine.Run(ctx, m, p.image.Schema, r, h, func(state *machine.State) error {
		calls := invocation{state: state, ops: p.image.Calls}
		return calls.run(ctx, p.image.Code, m.Limits.MemoryBytes, string(r.Method))
	})
}

type invocation struct {
	state   *machine.State
	ops     []backend.Call
	strings []string
	err     error
}

func (h *invocation) tick() uint32 {
	if h.err == nil {
		h.err = h.state.Tick()
	}
	if h.err != nil {
		return 1
	}
	return 0
}

func (h *invocation) apply(x, y, z, index uint64) uint64 {
	if h.err != nil {
		return 0
	}
	if index >= uint64(len(h.ops)) {
		h.err = api.Denied
		return 0
	}
	site := h.ops[index]
	var args [3]machine.Value
	for i, v := range [3]uint64{x, y, z} {
		switch site.Kinds[i] {
		case "string", "optional":
			if v == 0 && site.Kinds[i] == "optional" {
				args[i].Missing = true
			} else if v == 0 || v > uint64(len(h.strings)) {
				h.err = api.Invalid
				return 0
			} else {
				args[i].S = h.strings[v-1]
			}
		default:
			args[i].N = int64(v)
		}
	}
	out, err := h.state.Apply(site.Node, args)
	if err != nil {
		h.err = err
		return 0
	}
	if out.Missing {
		return 0
	}
	if site.Node.Type == "string" || site.Node.Type == "optional" {
		h.strings = append(h.strings, out.S)
		return uint64(len(h.strings))
	}
	return uint64(out.N)
}

func (h *invocation) run(ctx context.Context, code []byte, memory int, export string) error {
	if ctx.Err() != nil {
		return api.Public(ctx.Err())
	}
	cfg := wazero.NewRuntimeConfigInterpreter().WithCoreFeatures(guest.CoreFeaturesV1).
		WithMemoryLimitPages(uint32(memory >> 16)).WithCloseOnContextDone(true)
	runtime := wazero.NewRuntimeWithConfig(ctx, cfg)
	defer runtime.Close(context.Background())
	_, err := runtime.NewHostModuleBuilder(backend.Host).
		NewFunctionBuilder().WithFunc(h.tick).Export("tick").
		NewFunctionBuilder().WithFunc(h.apply).Export("apply").Instantiate(ctx)
	if err != nil {
		return api.Unavailable
	}
	mod, err := runtime.InstantiateWithConfig(ctx, code, wazero.NewModuleConfig().WithStartFunctions())
	if err == nil {
		fn := mod.ExportedFunction(export)
		if fn == nil {
			return api.Unsupported
		}
		_, err = fn.Call(ctx)
	}
	if h.err != nil {
		return api.Public(h.err)
	}
	if ctx.Err() != nil {
		return api.Public(ctx.Err())
	}
	if err != nil {
		return api.Denied
	}
	return nil
}
