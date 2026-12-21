// Command classprobe exercises a complete synthetic class through the native SDK, including failed calls.
package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"reflect"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/pkg/sdk"
	"github.com/geekjapan/JD-2J/runtime/dsl"
	"github.com/geekjapan/JD-2J/runtime/wasm"
)

type fixture struct {
	Status int
	Body   string
	calls  []api.Fetch
}

func (*fixture) NowMS() int64                       { return 1735689600000 }
func (*fixture) Sleep(context.Context, int64) error { return api.Denied }
func (h *fixture) Fetch(_ context.Context, f api.Fetch) (api.Response, error) {
	h.calls = append(h.calls, f)
	if len(h.calls) != 1 {
		return api.Response{}, api.Denied
	}
	return api.Response{Status: h.Status, Body: []byte(h.Body)}, nil
}

type outcome struct {
	Method api.Method
	Calls  []api.Fetch
	Result *api.Result
	Error  string
}

func main() {
	var input struct {
		Runtime string
		Module  []byte
		URL     string
		Pages   []fixture
	}
	d := json.NewDecoder(io.LimitReader(os.Stdin, 2*api.MaxDocument))
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || d.Decode(new(any)) != io.EOF {
		os.Exit(2)
	}
	load := dsl.Load
	if input.Runtime == "wasm" {
		load = wasm.Load
	} else if input.Runtime != "dsl" {
		os.Exit(2)
	}
	p, err := load(input.Module)
	if err != nil {
		os.Exit(2)
	}
	m := p.Manifest()
	grant := func() api.Grant {
		return api.Grant{Pinned: m.Digest(), User: m.Permissions, System: m.Permissions, Limits: m.Limits}
	}
	var results []outcome
	for i, method := range m.Methods {
		if i >= len(input.Pages) {
			os.Exit(2)
		}
		h := &input.Pages[i]
		r := api.Request{API: api.Version, Method: method, URL: input.URL}
		value, err := sdk.Execute(context.Background(), p, r, h, grant)
		item := outcome{Method: method, Calls: h.calls, Result: &value}
		if err != nil {
			if !reflect.DeepEqual(value, api.Result{}) {
				os.Exit(2)
			}
			item.Result = nil
			item.Error = err.Error()
		}
		results = append(results, item)
		if err != nil {
			break
		}
	}
	report := struct {
		Runtime, Kind, Digest string
		Features              []string
		Trace                 []outcome
	}{m.Runtime, m.Kind, api.Sum(input.Module), m.Permissions.Features, results}
	if len(m.Dependencies) != 0 || json.NewEncoder(os.Stdout).Encode(report) != nil {
		os.Exit(2)
	}
}
