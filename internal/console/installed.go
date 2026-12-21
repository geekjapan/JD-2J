package console

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/geekjapan/JD-2J/internal/download"
	"github.com/geekjapan/JD-2J/internal/update"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

func pinCrawler(pins map[string]update.Policy, raw string) error {
	slot, rest, ok := strings.Cut(raw, ",")
	id, runtime, _ := strings.Cut(slot, ".")
	origin, key, _ := strings.Cut(rest, ",")
	public, err := hex.DecodeString(key)
	policy := update.Policy{Key: public, Plugin: id, Runtime: runtime, Origin: origin}
	if _, exists := pins[slot]; !ok || err != nil || !policy.Valid() || exists {
		return errConfig
	}
	pins[slot] = policy
	return nil
}

func fingerprint(p update.Policy) string {
	return api.Sum([]byte(p.Slot() + "\n" + p.Origin + "\n" + string(p.Key)))
}

// Keep an epoch only for continuously trusted pins. Restoring a pin never revives old jobs.
func (s *Server) configureCrawlers(pins map[string]update.Policy) error {
	c := s.config
	c.Trust = make(map[string]string, len(pins))
	for _, pin := range pins {
		key := fingerprint(pin)
		epoch := s.Trust[key]
		if epoch == "" {
			epoch = "r" + rand.Text()
		}
		c.Trust[key] = epoch
	}
	if !maps.Equal(s.Trust, c.Trust) && s.save(c) != 200 {
		return errConfig
	}
	s.crawlers = pins
	return nil
}

// Only Core holds this transfer grant. Its provenance binds even a re-signed rollback to a new plan.
func linkManifest(policy update.Policy, state download.Installed, p api.Plugin) api.Manifest {
	m := p.Manifest()
	return api.Manifest{
		Schema: api.Version, API: api.Version, ID: policy.Slot(), Version: m.Version,
		Kind: "hoster", Runtime: "sdk", Pattern: m.Pattern, Methods: []api.Method{api.PrepareDownload},
		Permissions: api.Permissions{Origins: []string{policy.Origin}, Features: []string{"download"}},
		Limits:      m.Limits,
		Source: api.Source{Repository: "local", Revision: strconv.FormatInt(state.Sequence, 10),
			File: policy.Slot() + ".jd2j", SHA256: api.Sum(state.Signed), License: m.Source.License, Copyright: m.Source.Copyright},
	}
}

func (s *Server) resolveInstalled(ctx context.Context, policy update.Policy, input string) (api.Manifest, *api.Plan, error) {
	state, err := s.db.Installed(ctx, policy.Slot())
	if err != nil {
		return api.Manifest{}, nil, err
	}
	p, expires, err := policy.Current(state)
	if err != nil {
		return api.Manifest{}, nil, err
	}
	link, err := update.Invoke(ctx, p, input)
	if err != nil {
		return api.Manifest{}, nil, err
	}
	plan := api.DirectPlan(link, "download.bin", time.Now().UnixMilli())
	plan.ExpiresMS = min(plan.ExpiresMS, expires*1000)
	return linkManifest(policy, state, p), plan, nil
}

func (s *Server) authorize(principal string, x download.Intent, current download.Lookup) (api.Grant, error) {
	id := x.Manifest.ID
	policy, ok := s.crawlers[id]
	if !ok {
		g, allowed := s.grant(principal, id)
		if !allowed {
			return api.Grant{}, api.Denied
		}
		return g, nil
	}
	plan := x.Plan
	if plan == nil || plan.Resume || plan.Split || plan.Connections != 1 || plan.Retries > 1 {
		return api.Grant{}, api.Denied
	}
	state, err := current(id)
	if err != nil {
		return api.Grant{}, err
	}
	p, expires, err := policy.Current(state)
	if err != nil {
		return api.Grant{}, err
	}
	if plan.ExpiresMS > expires*1000 {
		return api.Grant{}, api.Denied
	}
	g := grantFor(linkManifest(policy, state, p))
	c := s.live.Load()
	if x.Trust == "" || x.Trust != c.Trust[fingerprint(policy)] || !c.operator(principal) {
		return api.Grant{}, api.Denied
	}
	return g, nil
}
