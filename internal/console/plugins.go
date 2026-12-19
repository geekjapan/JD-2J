package console

import (
	"context"
	"crypto/rand"
	"errors"
	"maps"
	"net/http"
	"strings"

	"github.com/geekjapan/JD-2J/internal/broker"
	"github.com/geekjapan/JD-2J/internal/download"
	"github.com/geekjapan/JD-2J/internal/network"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/plugins/examples"
)

const sampleOrigin = "https://files.example"
const hoster = "example-hoster"
const crawler = "example-crawler"

type site struct {
	Plugin string `json:"plugin"`
	Origin string `json:"origin"`
	Ref    string `json:"ref"`
}

type catalog struct {
	config
	loaded map[string]api.Plugin
}

func (s *Server) prepare(c config) (*catalog, error) {
	if !c.validate() || len(c.Sites) > 64 || c.Sites == nil || len(c.Origins) != 2 {
		return nil, errConfig
	}
	result := &catalog{c, make(map[string]api.Plugin)}
	for id, enabled := range c.Plugins {
		origin := c.Origins[id]
		u, err := network.Parse(origin)
		if err != nil || network.Origin(u) != origin || origin != sampleOrigin && s.policy.Check(u) != nil {
			return nil, errConfig
		}
		if !enabled {
			continue
		}
		var p api.Plugin
		switch id {
		case hoster:
			p, err = examples.Alias(origin)
		case crawler:
			p = examples.Crawler{Origin: origin}
		}
		if err != nil || p == nil || p.Manifest().Validate() != nil || p.Manifest().ID != id {
			return nil, errConfig
		}
		result.loaded[id] = p
	}
	seen := make(map[string]bool)
	for name, entry := range c.Sites {
		if !account.MatchString(name) || entry.Plugin != hoster || entry.Origin != c.Origins[hoster] || !privateID.MatchString(entry.Ref) || seen[entry.Ref] {
			return nil, errConfig
		}
		seen[entry.Ref] = true
	}
	return result, nil
}

func (c config) display(role string) map[string]any {
	refs := map[string]string{}
	if role == "operator" || role == "admin" {
		for key, v := range c.Sites {
			refs[key] = v.Plugin
		}
	}
	return map[string]any{"settings": c.Settings, "plugins": c.Plugins, "origins": c.Origins, "sites": refs}
}

// Workers may be checking an accepted plan while an administrator revokes it.
func (s *Server) grant(principal, id string) (api.Grant, bool) {
	c := s.live.Load()
	subject, ref, withSite := strings.Cut(principal, ".")
	allowed := subject == "admin" || subject == "operator"
	for _, user := range c.Accounts {
		if subject == user.ID && user.Role == "operator" {
			allowed = true
			break
		}
	}
	p := c.loaded[id]
	if p == nil || !allowed {
		return api.Grant{}, false
	}
	if withSite {
		allowed := false
		for _, site := range c.Sites {
			if site.Plugin == id && site.Ref == ref {
				allowed = true
				break
			}
		}
		if !allowed {
			return api.Grant{}, false
		}
	}
	m := p.Manifest()
	return api.Grant{Pinned: m.Digest(), User: m.Permissions, System: m.Permissions, Limits: m.Limits}, true
}

func (s *Server) changePlugin(raw []byte) int {
	var input struct {
		ID, Origin string
		Enabled    bool
	}
	c := s.config
	if !decode(raw, "id enabled", "origin", &input) {
		return 400
	}
	if _, ok := c.Plugins[input.ID]; !ok {
		return 400
	}
	c.Plugins = maps.Clone(c.Plugins)
	c.Plugins[input.ID] = input.Enabled
	if input.Origin != "" && input.Origin != c.Origins[input.ID] {
		if input.ID == hoster && len(c.Sites) != 0 {
			return 409
		}
		c.Origins = maps.Clone(c.Origins)
		c.Origins[input.ID] = input.Origin
	}
	return s.save(c)
}

func (s *Server) changeSite(raw []byte) int {
	var input struct{ Name, Plugin string }
	if !decode(raw, "name plugin", "", &input) || !account.MatchString(input.Name) {
		return 400
	}
	c := s.config
	c.Sites = maps.Clone(c.Sites)
	_, exists := c.Sites[input.Name]
	switch input.Plugin {
	case "remove":
		if !exists {
			return 404
		}
		delete(c.Sites, input.Name)
	case hoster:
		if !c.Plugins[hoster] {
			return 403
		}
		if exists {
			return 409
		}
		c.Sites[input.Name] = site{hoster, c.Origins[hoster], "r" + rand.Text()}
	default:
		return 400
	}
	return s.save(c)
}

func (s *Server) resolve(ctx context.Context, actor, id, account, url string) (string, api.Manifest, api.Result, error) {
	p := s.live.Load().loaded[id]
	if p == nil {
		return "", api.Manifest{}, api.Result{}, api.Denied
	}
	m := p.Manifest()
	req := api.Request{API: api.Version, Method: m.Methods[0], URL: url}
	principal := actor
	if user, ok := s.Accounts[actor]; ok {
		principal = user.ID
	}
	if account != "" {
		site, ok := s.Sites[account]
		if !ok || site.Plugin != id {
			return "", api.Manifest{}, api.Result{}, api.Denied
		}
		req.AccountRef = site.Ref
		req.OperationID = rand.Text()
		principal += "." + site.Ref
	}
	out, err := broker.Execute(ctx, p, req, func() api.Grant { g, _ := s.grant(principal, id); return g })
	return principal, m, out, err
}

func (s *Server) enqueue(r *http.Request, actor string, raw []byte) (int, any) {
	input := struct {
		download.Spec
		RequestedParts *int   `json:"parts"`
		Plugin         string `json:"plugin"`
		Site           string `json:"site"`
	}{}
	input.Priority = s.Settings.Priority
	if !decode(raw, "url name", "parts priority sha256 size plugin site", &input) || input.Validate() != nil {
		return 400, nil
	}
	if input.RequestedParts != nil {
		if *input.RequestedParts < 1 || *input.RequestedParts > 16 {
			return 400, nil
		}
		input.Parts = *input.RequestedParts
	}
	u, _ := network.Parse(input.URL)
	if s.policy.Check(u) != nil {
		return 403, nil
	}
	var job download.Job
	var err error
	if input.Plugin == "" {
		if input.Site != "" {
			return 400, nil
		}
		if input.Parts == 0 {
			input.Parts = s.Settings.Parts
		}
		job, err = s.db.Add(input.Spec)
	} else {
		if input.Parts > 1 || s.Origins[input.Plugin] == sampleOrigin {
			return 403, nil
		}
		principal, m, out, e := s.resolve(r.Context(), actor, input.Plugin, input.Site, input.URL)
		if e != nil || out.Plan == nil {
			return 403, nil
		}
		plan := out.Plan
		plan.Name = input.Name
		plan.SHA256 = strings.ToLower(input.SHA256)
		plan.Size = input.Size
		job, err = s.db.AddPlan(principal, download.Intent{Manifest: m, Plan: plan}, input.Priority)
	}
	s.reportStorage(err)
	if errors.Is(err, download.ErrCollision) || errors.Is(err, download.ErrName) {
		return 409, nil
	}
	if errors.Is(err, api.Denied) || errors.Is(err, api.Expired) {
		return 403, nil
	}
	if err != nil {
		return 503, nil
	}
	return 201, safe(job)
}
