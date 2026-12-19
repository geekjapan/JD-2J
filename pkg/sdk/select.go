package sdk

import api "github.com/geekjapan/JD-2J/pkg/pluginapi"

// Selection is safe to log even when execution fails.
type Selection struct {
	ID      string `json:"id"`
	Runtime string `json:"runtime"`
	Reason  string `json:"reason"`
}

// Select compares installed native variants of one plugin before any invocation.
// Execute rechecks the request and the current grant after selection.
func Select(variants []api.Plugin, preferred string, r api.Request, current func(string) api.Grant) (api.Plugin, Selection, error) {
	var none Selection
	if current == nil {
		return nil, none, api.Invalid
	}
	if preferred != "" && preferred != "dsl" && preferred != "wasm" {
		return nil, none, api.Unsupported
	}
	if len(variants) == 0 {
		return nil, none, api.Unsupported
	}
	if len(variants) > 2 {
		return nil, none, api.Conflict
	}
	byRuntime := map[string]api.Plugin{}
	var identity, id string
	for _, p := range variants {
		if p == nil {
			return nil, none, api.Invalid
		}
		m := p.Manifest()
		if err := m.Validate(); err != nil {
			return nil, none, err
		}
		if m.Runtime != "dsl" && m.Runtime != "wasm" {
			return nil, none, api.Unsupported
		}
		if byRuntime[m.Runtime] != nil {
			return nil, none, api.Conflict
		}
		byRuntime[m.Runtime] = p
		m.Runtime = "dsl"
		digest := m.Digest()
		if identity != "" && identity != digest {
			return nil, none, api.Conflict
		}
		identity, id = digest, m.ID
	}
	runtime, reason := "dsl", "dsl_first"
	if preferred != "" {
		if byRuntime[preferred] == nil {
			return nil, none, api.Unsupported
		}
		runtime, reason = preferred, "configured"
	} else if len(variants) == 1 {
		reason = "only_variant"
		if byRuntime["dsl"] == nil {
			runtime = "wasm"
		}
	}
	check := func(name string) error { return current(name).Request(byRuntime[name].Manifest(), r) }
	if err := check(runtime); err != nil {
		if reason != "dsl_first" || err != api.Denied || check("wasm") != nil {
			return nil, none, err
		}
		runtime, reason = "wasm", "dsl_denied"
	}
	return byRuntime[runtime], Selection{ID: id, Runtime: runtime, Reason: reason}, nil
}
