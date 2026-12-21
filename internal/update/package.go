// Package update installs signed, offline, single-link crawlers.
package update

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/geekjapan/JD-2J/internal/filename"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/runtime/dsl"
	"github.com/geekjapan/JD-2J/runtime/wasm"
)

const domain = "JD-2J crawler package v1\n"
const MaxBytes = ed25519.SignatureSize + len(domain) + api.MaxDocument

var sha = regexp.MustCompile(`^[0-9a-f]{64}$`)
var commit = regexp.MustCompile(`^[0-9a-f]{40}$`)
var id = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

func validID(s string) bool {
	return id.MatchString(s) && filename.Valid(s)
}

type Draft struct {
	Plugin     string `json:"plugin"`
	Runtime    string `json:"runtime"`
	Sequence   int64  `json:"sequence"`
	Issued     int64  `json:"issued"`
	Expires    int64  `json:"expires"`
	Rollout    int    `json:"rollout"`
	RollbackOf int    `json:"rollback_of"`
	Revision   int    `json:"revision"`
	Tree       string `json:"tree"`
	Head       string `json:"head"`
	Pull       int    `json:"pull"`
	Review     string `json:"review"`
	Digest     string `json:"digest"`
	License    string `json:"license"`
	Input      string `json:"input"`
	Expected   string `json:"expected"`
	Payload    []byte `json:"payload"`
}

type bundle struct {
	Draft      Draft           `json:"draft"`
	Manifest   api.Manifest    `json:"manifest"`
	Notice     string          `json:"notice"`
	SBOM       json.RawMessage `json:"sbom"`
	Provenance json.RawMessage `json:"provenance"`
}

var ceiling = api.Limits{Millis: 2000, MemoryBytes: 8 << 20, Steps: 1024, Requests: 0, ResponseBytes: 65536}

func (d Draft) load() (api.Plugin, error) {
	if !validID(d.Plugin) || d.Sequence < 1 || d.Revision < 1 || d.Revision > 999999999 ||
		d.RollbackOf != 0 && (d.RollbackOf <= d.Revision || d.RollbackOf > 999999999) ||
		d.Issued < 1 || d.Expires <= d.Issued || d.Expires-d.Issued > 31*86400 || d.Rollout < 1 || d.Rollout > 100 ||
		!sha.MatchString(d.Tree) || !sha.MatchString(d.Review) || !commit.MatchString(d.Head) || d.Pull < 1 ||
		api.Sum(d.Payload) != d.Digest || !known(d.License) || len(d.License) > 65536 {
		return nil, api.Invalid
	}
	load := dsl.Load
	if d.Runtime == "wasm" {
		load = wasm.Load
	} else if d.Runtime != "dsl" {
		return nil, api.Unsupported
	}
	p, err := load(d.Payload)
	if err != nil {
		return nil, api.Invalid
	}
	m := p.Manifest()
	v := strconv.Itoa(d.Revision)
	if m.Validate() != nil || m.ID != d.Plugin || m.Runtime != d.Runtime || m.Kind != "crawler" ||
		m.Version != "1.0."+v || m.Source.Revision != "r"+v || !known(m.Source.License) || !known(m.Source.Copyright) ||
		len(m.Dependencies) != 0 || !slices.Equal(m.Methods, []api.Method{api.CrawlLinks}) || !m.Limits.Within(ceiling) ||
		!slices.Equal(m.Permissions.Features, []string{"links"}) || len(m.Permissions.Origins) != 1 ||
		!strings.HasPrefix(m.Permissions.Origins[0], "https://") || !m.Permissions.Allows(d.Input, "links") || !m.Permissions.Allows(d.Expected, "links") {
		return nil, api.Denied
	}
	return p, nil
}

func known(s string) bool {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "", "NOASSERTION", "NONE", "UNKNOWN":
		return false
	}
	return !strings.ContainsRune(s, 0)
}

// Reconstruct both attestations from the bytes admitted by the normal runtime.
func (d Draft) encode(m api.Manifest) ([]byte, error) {
	const project = "https://github.com/geekjapan/JD-2J"
	name := d.Plugin + "." + d.Runtime
	type obj = map[string]any
	bom, err := json.Marshal(obj{"bomFormat": "CycloneDX", "specVersion": "1.6", "version": 1,
		"components": []obj{{"type": "library", "name": name, "version": m.Version, "copyright": m.Source.Copyright,
			"licenses": []obj{{"license": obj{"name": m.Source.License}}},
			"hashes":   []obj{{"alg": "SHA-256", "content": d.Digest}}}}})
	if err != nil {
		return nil, err
	}
	stmt, err := json.Marshal(obj{"_type": "https://in-toto.io/Statement/v1", "subject": []obj{{"name": name, "digest": obj{"sha256": d.Digest}}},
		"predicateType": "https://slsa.dev/provenance/v1", "predicate": obj{
			"buildDefinition": obj{"buildType": project + "/compiler/crawler/v1",
				"externalParameters": obj{"plugin": m.ID, "runtime": m.Runtime, "review": d.Review, "pull": d.Pull},
				"resolvedDependencies": []obj{
					{"uri": m.Source.Repository + "@" + m.Source.Revision, "digest": obj{"sha256": d.Tree}},
					{"name": m.Source.File, "digest": obj{"sha256": m.Source.SHA256}},
					{"uri": "git+" + project + ".git", "digest": obj{"gitCommit": d.Head}},
				}},
			"runDetails": obj{"builder": obj{"id": project + "/compiler/local"}}}})
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(bundle{d, m, m.Source.Copyright + "\n" + m.Source.License, bom, stmt})
	if err != nil || len(raw) > api.MaxDocument {
		return nil, api.Limit
	}
	return append([]byte(domain), raw...), nil
}

// Prepare returns unsigned bytes. Only the independent release controller may authorize signing.
func Prepare(raw []byte) ([]byte, error) {
	d, err := api.Decode[Draft](raw)
	if err != nil {
		return nil, err
	}
	p, err := d.load()
	if err != nil {
		return nil, err
	}
	return d.encode(p.Manifest())
}

type Policy struct {
	Key                     ed25519.PublicKey
	Plugin, Runtime, Origin string
	Cohort                  int
}

func (policy Policy) Valid() bool {
	permissions := api.Permissions{Origins: []string{policy.Origin}, Features: []string{"links"}}
	return validID(policy.Plugin) && (policy.Runtime == "dsl" || policy.Runtime == "wasm") &&
		policy.Cohort >= 0 && policy.Cohort < 100 && len(policy.Key) == ed25519.PublicKeySize &&
		strings.HasPrefix(policy.Origin, "https://") && permissions.Validate() == nil
}

// VerifySignature checks the signer of a crawler package. Installation also validates its contents.
func VerifySignature(key ed25519.PublicKey, raw []byte) bool {
	return len(key) == ed25519.PublicKeySize && len(raw) <= MaxBytes &&
		len(raw) > ed25519.SignatureSize+len(domain) &&
		bytes.HasPrefix(raw[ed25519.SignatureSize:], []byte(domain)) &&
		ed25519.Verify(key, raw[ed25519.SignatureSize:], raw[:ed25519.SignatureSize])
}

func (policy Policy) open(raw []byte) (Draft, api.Plugin, error) {
	if !policy.Valid() || !VerifySignature(policy.Key, raw) {
		return Draft{}, nil, api.Denied
	}
	body := raw[ed25519.SignatureSize:]
	b, err := api.Decode[bundle](body[len(domain):])
	d := b.Draft
	if err != nil || policy.Plugin != d.Plugin || policy.Runtime != d.Runtime {
		return Draft{}, nil, api.Denied
	}
	p, err := d.load()
	if err != nil || p.Manifest().Permissions.Origins[0] != policy.Origin {
		return Draft{}, nil, api.Denied
	}
	expected, err := d.encode(p.Manifest())
	if err != nil || !bytes.Equal(body, expected) {
		return Draft{}, nil, api.Invalid
	}
	return d, p, nil
}
