package update

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/geekjapan/JD-2J/internal/download"
	"github.com/geekjapan/JD-2J/internal/network"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	ir "github.com/geekjapan/JD-2J/pkg/pluginir"
	"github.com/geekjapan/JD-2J/plugins/examples"
	"github.com/geekjapan/JD-2J/runtime/dsl"
)

const origin = "https://files.example"

func fixture(t *testing.T) (Policy, []byte) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m := examples.Crawler{Origin: origin}.Manifest()
	m.Runtime = "dsl"
	m.Version = "1.0.1"
	m.Source.Revision = "r1"
	m.Permissions.Features = []string{"links"}
	m.Limits = ceiling
	pos := ir.Position{Line: 1, Column: 1}
	link := ir.Node{At: pos, Op: "link", Type: "void", Args: []ir.Node{{At: pos, Op: "input", Type: "string"}}}
	data, err := dsl.Encode(ir.Program{Schema: ir.Version, Manifest: m, Functions: []ir.Function{{Method: api.CrawlLinks, Body: []ir.Node{link}}}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	url := origin + "/item/a"
	d := Draft{Plugin: m.ID, Runtime: "dsl", Sequence: 1, Issued: now - 10, Expires: now + 60, Rollout: 100, Revision: 1,
		Tree: api.Sum(nil), Head: strings.Repeat("1", 40), Pull: 1, Review: api.Sum(data), Digest: api.Sum(data),
		License: "local test only", Input: url, Expected: url, Payload: data}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	body, err := Prepare(raw)
	if err != nil {
		t.Fatal(err)
	}
	return Policy{Key: pub, Plugin: m.ID, Runtime: m.Runtime, Origin: origin}, append(ed25519.Sign(key, body), body...)
}

func TestPortablePluginID(t *testing.T) {
	p, _ := fixture(t)
	for _, name := range []string{"con", "aux", "nul", "com1", "lpt3", "prn"} {
		p.Plugin = name
		if p.Valid() {
			t.Fatalf("reserved package filename %s", name)
		}
	}
	p.Plugin = "aux-cache"
	if !p.Valid() {
		t.Fatal("ordinary portable name rejected")
	}
}

func TestRegistryFetch(t *testing.T) {
	p, signed := fixture(t)
	ctx := t.Context()
	open := func() *download.Engine {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
		db, err := download.Open(dir, download.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		})
		return db
	}
	sender, db := open(), open()
	if err := p.Install(ctx, sender, signed, ReleaseTrust{SHA256: api.Sum(signed)}); err != nil {
		t.Fatal(err)
	}
	site := filepath.Join(t.TempDir(), "registry")
	if err := p.Stage(ctx, sender, site); err != nil {
		t.Fatal(err)
	}
	serve := http.FileServer(http.Dir(site))
	var mode atomic.Int32
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/example-crawler.dsl.jd2j" || r.Method != "GET" {
			t.Error("unexpected request")
		}
		switch mode.Load() {
		case 0:
			serve.ServeHTTP(w, r)
		case 1:
			w.Header().Set("Content-Length", "500")
			w.Write(signed[:100])
		case 2:
			http.Redirect(w, r, "/other", 302)
		case 3:
			w.WriteHeader(503)
		}
	}))
	defer s.Close()
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	netPolicy := network.Policy{FixtureOrigin: s.URL, FixtureRoots: roots, Origins: []string{s.URL}}
	for _, endpoint := range []string{s.URL, "http://files.example", origin + "/path", origin + "?q=x"} {
		if _, err := p.Fetch(ctx, endpoint); err == nil {
			t.Fatal("unsafe registry accepted")
		}
	}
	raw, err := p.fetch(ctx, s.URL, netPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Install(ctx, db, raw, ReleaseTrust{SHA256: api.Sum(signed)}); err != nil {
		t.Fatal(err)
	}
	for n := int32(1); n <= 3; n++ {
		mode.Store(n)
		if _, err := p.fetch(ctx, s.URL, netPolicy); err == nil {
			t.Fatalf("broken fetch %d", n)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := p.fetch(cancelled, s.URL, netPolicy); err == nil {
		t.Fatal("cancelled fetch")
	}
	url := origin + "/item/b"
	if got, err := p.Crawl(ctx, db, url); err != nil || got != url {
		t.Fatal("lost working version", err)
	}
	for _, field := range []string{"key", "plugin", "origin", "runtime", "cohort"} {
		bad := p
		switch field {
		case "key":
			other, _, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			bad.Key = other
		case "plugin":
			bad.Plugin = "wrong"
		case "origin":
			bad.Origin = "https://other.example"
		case "runtime":
			bad.Runtime = "wasm"
		case "cohort":
			bad.Cohort = 100
		}
		if _, _, err := bad.open(raw); err == nil {
			t.Error("accepted trust change", field)
		}
	}
	if err := p.Install(ctx, db, raw, ReleaseTrust{SHA256: api.Sum(signed)}); !errors.Is(err, api.Conflict) {
		t.Fatal("accepted replay", err)
	}
}

func TestCurrent(t *testing.T) {
	d := Draft{Issued: 10, Expires: 20}
	if d.current(9) || !d.current(10) || !d.current(19) || d.current(20) {
		t.Fatal("validity interval")
	}
}

func TestSignedCrawlerScope(t *testing.T) {
	policy, raw := fixture(t)
	d, _, err := policy.open(raw)
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	policy.Key = pub
	for _, kind := range []string{"expanded", ir.ObservationVersion, ir.InspectionVersion, ir.FeatureVersion} {
		t.Run(kind, func(t *testing.T) {
			p, err := dsl.Parse(d.Payload)
			if err != nil {
				t.Fatal(err)
			}
			if kind == "expanded" {
				p.Manifest.Permissions.Features = []string{"download", "links"}
			} else {
				p.Schema = kind
			}
			modified := d
			modified.Payload, err = dsl.Encode(p)
			if err != nil {
				t.Fatal(err)
			}
			modified.Digest = api.Sum(modified.Payload)
			body, err := modified.encode(p.Manifest)
			if err != nil {
				t.Fatal(err)
			}
			state := download.Installed{Sequence: d.Sequence, Highest: d.Revision, Signed: append(ed25519.Sign(key, body), body...)}
			if _, _, err := policy.Current(state); err == nil {
				t.Fatal("signature admitted unsupported permissions or loader")
			}
		})
	}
}
