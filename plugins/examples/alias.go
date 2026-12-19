package examples

import (
	_ "embed"
	"regexp"

	"github.com/geekjapan/JD-2J/internal/network"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/runtime/dsl"
)

//go:embed alias.yaml
var alias []byte

//go:embed alias.md
var recipe []byte

func Alias(origin string) (api.Plugin, error) {
	u, err := network.Parse(origin)
	if err != nil || network.Origin(u) != origin {
		return nil, api.Denied
	}
	p, err := dsl.Parse(alias)
	if err != nil || api.Sum(recipe) != p.Manifest.Source.SHA256 {
		return nil, api.Invalid
	}
	p.Manifest.Permissions.Origins = []string{origin}
	p.Manifest.Pattern = regexp.QuoteMeta(origin) + "/item/[a-z0-9]+"
	data, err := dsl.Encode(p)
	if err != nil {
		return nil, err
	}
	return dsl.Load(data)
}
