//go:build legacy_lab && (darwin || linux)

package legacy

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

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
				testLifecycle(t, supervisor, m, req, current)
				req.URL = base + "/unsupported"
				if _, err := supervisor.Execute(t.Context(), "fixture", m, req, offlineHost{}, current); err != api.Unsupported {
					t.Fatal("unsupported API", err)
				}
			}
		})
	}
}

func testLifecycle(t *testing.T, s *Supervisor, m api.Manifest, r api.Request, current func() api.Grant) {
	t.Helper()
	worker := func() (string, string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.worker == nil {
			return "", ""
		}
		args := s.worker.cmd.Args
		id := args[len(args)-1]
		if !containerID.MatchString(id) || !strings.HasPrefix(args[2], "unix:///") {
			t.Fatal("unexpected Docker process")
		}
		return args[2], id
	}
	host, original := worker()
	absent := func(id string) {
		if !containerID.MatchString(id) {
			t.Fatal("missing worker")
		}
		out, err := exec.CommandContext(t.Context(), "docker", "--host", host, "ps", "-aq", "--filter", "id="+id).Output()
		if err != nil || len(out) != 0 {
			t.Fatal("container remained after shutdown")
		}
	}
	call := func(want error) {
		t.Helper()
		result, err := s.Execute(t.Context(), "another", m, r, offlineHost{}, current)
		if err != want || err == nil && result.Status != "ok" {
			t.Fatalf("restart expected %v, got %v", want, err)
		}
	}
	call(nil)
	_, second := worker()
	if original == second || second == "" {
		t.Fatal("principal reuse")
	}
	absent(original)
	if err := exec.CommandContext(t.Context(), "docker", "--host", host, "kill", second).Run(); err != nil {
		t.Fatal(err)
	}
	call(api.Unavailable)
	absent(second)
	call(nil)
	_, third := worker()
	until := time.Now().Add(12 * time.Second)
	for {
		if _, id := worker(); id == "" {
			break
		}
		if time.Now().After(until) {
			t.Fatal("idle timeout exceeded")
		}
		time.Sleep(100 * time.Millisecond)
	}
	absent(third)
	call(nil)
	unsupported := r
	unsupported.Method = api.Authenticate
	if _, err := s.Execute(t.Context(), "another", m, unsupported, offlineHost{}, current); err != api.Unsupported {
		t.Fatal(err)
	}
	t.Log("real adapter: separate principal, terminated container, fresh restart, idle reap, unsupported method PASS")
}
