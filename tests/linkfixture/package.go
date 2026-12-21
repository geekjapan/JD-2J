// Package linkfixture builds an offline, single-link crawler for integration tests.
package linkfixture

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/geekjapan/JD-2J/compiler/wasm"
	"github.com/geekjapan/JD-2J/internal/update"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	ir "github.com/geekjapan/JD-2J/pkg/pluginir"
	"github.com/geekjapan/JD-2J/plugins/examples"
	"github.com/geekjapan/JD-2J/runtime/dsl"
)

func Sign(p update.Policy, key ed25519.PrivateKey, sequence, version, rollback int, lifetime int64) ([]byte, error) {
	m := examples.Crawler{Origin: p.Origin}.Manifest()
	m.Runtime, m.ID, m.Version, m.Source.Revision = "dsl", p.Plugin, fmt.Sprintf("1.0.%d", version), fmt.Sprintf("r%d", version)
	m.Permissions.Features = []string{"links"}
	m.Limits.Millis, m.Limits.Requests = 1000, 0
	pos := ir.Position{Line: 1, Column: 1}
	path := fmt.Sprintf("/v%d/", version)
	link := ir.Node{At: pos, Op: "link", Type: "void", Args: []ir.Node{
		{At: pos, Op: "replace", Type: "string", Args: []ir.Node{
			{At: pos, Op: "input", Type: "string"},
			{At: pos, Op: "text", Type: "string", Text: "/item/"},
			{At: pos, Op: "text", Type: "string", Text: path},
		}},
	}}
	program := ir.Program{Schema: ir.Version, Manifest: m, Functions: []ir.Function{{Method: api.CrawlLinks, Body: []ir.Node{link}}}}
	data, err := dsl.Encode(program)
	if p.Runtime == "wasm" && err == nil {
		data, err = program.Canonical()
		if err == nil {
			data, err = wasm.Compile(data)
		}
	}
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	raw, err := json.Marshal(update.Draft{
		Plugin: p.Plugin, Runtime: p.Runtime, Sequence: int64(sequence), Issued: now - 10, Expires: now + lifetime,
		Rollout: 100, Revision: version, RollbackOf: rollback, Tree: api.Sum(nil),
		Head: strings.Repeat("1", 40), Pull: 1, Review: api.Sum(data), Digest: api.Sum(data),
		License: "local test only", Input: p.Origin + "/item/a", Expected: p.Origin + path + "a", Payload: data,
	})
	if err != nil {
		return nil, err
	}
	body, err := update.Prepare(raw)
	if err != nil {
		return nil, err
	}
	return append(ed25519.Sign(key, body), body...), nil
}
