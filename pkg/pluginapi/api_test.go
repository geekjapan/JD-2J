package pluginapi_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/plugins/examples"
)

func TestPolicy(t *testing.T) {
	const origin = "https://files.example"
	m := examples.Hoster{Origin: origin}.Manifest()
	g := api.Grant{Pinned: m.Digest(), User: m.Permissions, System: m.Permissions, Limits: m.Limits}
	now := time.Unix(1, 0)
	plan := api.Plan{API: api.Version, URL: origin + "/target", Method: "GET", Name: "file", Connections: 1, ExpiresMS: 1001, Retryable: true}
	if err := g.Plan(m, plan, now); err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct {
		field  string
		change func(*api.Plan)
		want   api.Fault
	}{
		{"expiry", func(p *api.Plan) { p.ExpiresMS = 1000 }, api.Expired},
		{"api", func(p *api.Plan) { p.API = "2.0" }, api.UnknownVersion},
		{"origin", func(p *api.Plan) { p.URL = origin + ".invalid/path" }, api.Denied},
		{"credentials", func(p *api.Plan) { p.URL = "https://user:private@127.0.0.1/a" }, api.Denied},
		{"query", func(p *api.Plan) { p.URL += "?credential=hidden" }, api.Denied},
		{"denied retry", func(p *api.Plan) { p.Retryable = false; p.Retries = 1 }, api.RetryUnsafe},
		{"side effect", func(p *api.Plan) { p.Method = "POST" }, api.Unsupported},
		{"arbitrary header", func(p *api.Plan) { p.Headers = map[string]string{"Cookie": "hidden"} }, api.Denied},
		{"session", func(p *api.Plan) { p.SessionRef = "unbound" }, api.Denied},
		{"body", func(p *api.Plan) { p.BodyRef = "unbound" }, api.Denied},
		{"postprocess", func(p *api.Plan) { p.Postprocess = []string{"launch"} }, api.Unsupported},
		{"connections", func(p *api.Plan) { p.Connections = 2 }, api.Invalid},
		{"checksum", func(p *api.Plan) { p.SHA256 = "x" }, api.Invalid},
		{"name", func(p *api.Plan) { p.Name = "../escape" }, api.Invalid},
	} {
		t.Run(v.field, func(t *testing.T) {
			p := plan
			v.change(&p)
			if err := g.Plan(m, p, now); !errors.Is(err, v.want) {
				t.Fatalf("got %v, want %v", err, v.want)
			}
		})
	}
	for _, mutate := range []func(*api.Manifest){
		func(m *api.Manifest) { m.Schema = "other" }, func(m *api.Manifest) { m.API = "" }, func(m *api.Manifest) { m.Runtime = "shell" },
		func(m *api.Manifest) { m.Methods = []api.Method{"unknown"} },
		func(m *api.Manifest) { m.Permissions.Features = []string{"download", "secret"} },
		func(m *api.Manifest) { m.Permissions.Origins = []string{origin, origin} },
		func(m *api.Manifest) { m.Permissions.Origins = []string{"https://*.example"} },
		func(m *api.Manifest) { m.Permissions.Origins = []string{"https://other.example"} },
		func(m *api.Manifest) { m.Permissions.Features = []string{"exec"} },
		func(m *api.Manifest) { m.Limits.Steps++ },
		func(m *api.Manifest) { m.Source.License = "" },
	} {
		altered := m
		mutate(&altered)
		grant := g
		grant.Pinned = altered.Digest()
		if grant.Check(altered) == nil {
			t.Fatal("invalid manifest accepted")
		}
	}
	if err := g.Check(m); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	got, err := api.Decode[api.Manifest](b)
	if err != nil || got.Digest() != g.Pinned {
		t.Fatal(err)
	}
	for _, bad := range []string{`{"api":"other",` + string(b[1:]), `{"unknown":0,` + string(b[1:]), string(b) + "{}"} {
		if _, err := api.Decode[api.Manifest]([]byte(bad)); err == nil {
			t.Fatal("noncanonical manifest")
		}
	}
}

func TestExactPattern(t *testing.T) {
	const origin = "https://files.example"
	m := examples.Hoster{Origin: origin}.Manifest()
	m.Pattern = "\\Q" + origin + "\\E/(a|alpha)"
	g := api.Grant{Pinned: m.Digest(), User: m.Permissions, System: m.Permissions, Limits: m.Limits}
	r := api.Request{API: api.Version, Method: api.PrepareDownload, URL: origin + "/alpha"}
	if err := g.Request(m, r); err != nil {
		t.Fatal(err)
	}
	m.Pattern = `\Q` + r.URL
	g.Pinned = m.Digest()
	if err := g.Request(m, r); err != nil {
		t.Fatal(err)
	}
	r.URL += "z"
	if err := g.Request(m, r); err != api.Denied {
		t.Fatal(err)
	}
}
