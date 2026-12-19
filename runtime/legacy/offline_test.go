//go:build legacy_lab && (darwin || linux)

package legacy

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

type offlineHost struct{}

func (offlineHost) NowMS() int64                       { return 946684800000 }
func (offlineHost) Sleep(context.Context, int64) error { return api.Denied }
func (offlineHost) Fetch(context.Context, api.Fetch) (api.Response, error) {
	return api.Response{}, api.Denied
}

func TestOffline(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(filepath.Join(repo, "bridge/jdownloader/Offline.java"))
	if err != nil {
		t.Fatal(err)
	}
	supervisor := Offline(repo, os.Getenv("JD2J_VERIFIED_CACHE"))
	defer func() {
		if err := supervisor.Close(); err != nil {
			t.Error(err)
		}
	}()
	const base = "https://legacy.invalid"
	h, c, r := api.FetchMetadata, api.CrawlLinks, api.CheckAvailability
	cases := []struct {
		id                       string
		method                   api.Method
		status, normalized, name string
		size                     int64
		links                    []string
		delay                    int64
	}{
		{"metadata", h, "ok", "https://hightail.com/download/m0", "合成.bin", 4096, nil, 0},
		{"existing", h, "ok", "http://hightail.com/download/m0", "original.bin", 512, nil, 0},
		{"missing", h, "not-found", "https://hightail.com/download/m0", "", 0, nil, 0},
		{"redirect", c, "ok", "", "", 0, []string{"https://example.invalid/a%2Fb"}, 0},
		{"missing-location", c, "not-found", "", "", 0, nil, 0},
		{"not-found", c, "not-found", "", "", 0, nil, 0},
		{"rate-limit", r, "temporary", "", "", 0, nil, 3600000},
		{"after-redirect", r, "ok", "", "", 0, nil, 0},
	}
	if supervisor.worker != nil {
		t.Fatal("unexpected start")
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			m := api.Manifest{
				Schema: "1.0", API: api.Version, Version: "1.0.0", ID: "legacy-host", Kind: "hoster", Runtime: "legacy",
				Pattern: `https://legacy\.invalid/[a-z-]+`, Methods: []api.Method{tc.method},
				Permissions: api.Permissions{Origins: []string{"http://hightail.com", "https://hightail.com", base}, Features: []string{"metadata"}},
				Limits:      api.Limits{Millis: 60000, MemoryBytes: 64 << 20, Steps: 100, Requests: 0, ResponseBytes: 65536},
				Source:      api.Source{Repository: "local", Revision: "1", File: "bridge/jdownloader/Offline.java", SHA256: api.Sum(source), License: "LicenseRef-Project", Copyright: "JD-2J contributors"},
			}
			if tc.method == c {
				m.ID = "legacy-crawl"
				m.Kind = "crawler"
				m.Permissions = api.Permissions{Origins: []string{"https://example.invalid", base}, Features: []string{"links"}}
			} else if tc.method == r {
				m.ID = "legacy-retry"
				m.Permissions = api.Permissions{Origins: []string{base}, Features: []string{}}
			}
			current := func() api.Grant {
				return api.Grant{Pinned: m.Digest(), User: m.Permissions, System: m.Permissions, Limits: m.Limits}
			}
			req := api.Request{API: api.Version, URL: base + "/" + tc.id, Method: tc.method}
			got, err := supervisor.Execute(t.Context(), "fixture", m, req, offlineHost{}, current)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != tc.status || got.Plan != nil || got.URL != tc.normalized || !slices.Equal(got.Links, tc.links) || got.RetryAfterMS != tc.delay {
				t.Fatal("unexpected adapter result")
			}
			if (got.Metadata != nil) != (tc.name != "") || got.Metadata != nil && (got.Metadata.Name != tc.name || got.Metadata.Size == nil || *got.Metadata.Size != tc.size) {
				t.Fatal("unexpected metadata")
			}
			if tc.id == "after-redirect" {
				req.URL = base + "/unsupported"
				if _, err := supervisor.Execute(t.Context(), "fixture", m, req, offlineHost{}, current); err != api.Unsupported {
					t.Fatal("unsupported API", err)
				}
			}
		})
	}
}
