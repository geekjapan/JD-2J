// Package examples contains original, offline Hoster and Crawler SDK fixtures.
package examples

import (
	"context"
	_ "embed"
	"regexp"
	"strings"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

//go:embed plugins.go
var source []byte

type Hoster struct{ Origin string }
type Crawler struct{ Origin string }

func descriptor(origin, kind string, method api.Method, features []string) api.Manifest {
	return api.Manifest{
		Schema: api.Version, API: api.Version, ID: "example-" + kind, Version: "1.0.0", Runtime: "sdk", Kind: kind,
		Pattern: regexp.QuoteMeta(origin) + "/item/[a-z0-9]+", Methods: []api.Method{method},
		Permissions: api.Permissions{Origins: []string{origin}, Features: features},
		Limits:      api.Limits{Millis: 5000, MemoryBytes: 8 << 20, Steps: 100, Requests: 1, ResponseBytes: 4096},
		Source:      api.Source{Repository: "local", Revision: "1", File: "plugins/examples/plugins.go", SHA256: api.Sum(source), License: "LicenseRef-Project", Copyright: "JD-2J contributors"},
	}
}

func (h Hoster) Manifest() api.Manifest {
	return descriptor(h.Origin, "hoster", api.PrepareDownload, []string{"download"})
}
func (c Crawler) Manifest() api.Manifest {
	return descriptor(c.Origin, "crawler", api.CrawlLinks, []string{"download", "links"})
}

func resolve(r api.Request, h api.Host) api.Result {
	return api.Result{API: api.Version, Plan: &api.Plan{
		API: api.Version, Method: "GET", URL: strings.Replace(r.URL, "/item/", "/file/", 1), Name: "example.bin",
		Connections: 1, ExpiresMS: h.NowMS() + 60000, Retryable: true, Retries: 1,
	}}
}
func (Hoster) Invoke(_ context.Context, r api.Request, h api.Host) (api.Result, error) {
	return resolve(r, h), nil
}
func (Crawler) Invoke(_ context.Context, r api.Request, h api.Host) (api.Result, error) {
	out := resolve(r, h)
	out.Links = []string{out.Plan.URL}
	return out, nil
}
