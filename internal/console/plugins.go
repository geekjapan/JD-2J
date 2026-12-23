package console

import (
	"context"
	"crypto/rand"
	"errors"
	"maps"
	"net/http"
	"strings"
	"time"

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

func (c *Server) display(role string) map[string]any {
	refs := map[string]string{}
	if role == "operator" || role == "admin" {
		for key, v := range c.Sites {
			refs[key] = v.Plugin
		}
	}
	result := map[string]any{"settings": c.Settings, "plugins": c.Plugins, "origins": c.Origins, "sites": refs}
	if len(c.crawlers) > 0 {
		origins := make(map[string]string)
		for id, policy := range c.crawlers {
			origins[id] = policy.Origin
		}
		result["crawlers"] = origins
	}
	return result
}

// Workers may be checking an accepted plan while an administrator revokes it.
func (s *Server) grant(principal, id string) (api.Grant, bool) {
	c := s.live.Load()
	subject, ref, withSite := strings.Cut(principal, ".")
	p := c.loaded[id]
	if p == nil || !c.operator(subject) {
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
	return grantFor(p.Manifest()), true
}

func (c *catalog) operator(subject string) bool {
	if subject == "admin" || subject == "operator" {
		return true
	}
	for _, user := range c.Accounts {
		if subject == user.ID && user.Role == "operator" {
			return true
		}
	}
	return false
}

func grantFor(m api.Manifest) api.Grant {
	return api.Grant{Pinned: m.Digest(), User: m.Permissions, System: m.Permissions, Limits: m.Limits}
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
	principal := actor
	if user, ok := s.Accounts[actor]; ok {
		principal = user.ID
	}
	if policy, ok := s.crawlers[id]; ok && account == "" {
		m, plan, err := s.resolveInstalled(ctx, policy, url)
		return principal, m, api.Result{Plan: plan}, err
	}
	p := s.live.Load().loaded[id]
	if p == nil {
		return "", api.Manifest{}, api.Result{}, api.Denied
	}
	m := p.Manifest()
	req := api.Request{API: api.Version, Method: m.Methods[0], URL: url}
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

// PlanSummary is the public portion of an immutable approval request.
type PlanSummary struct {
	ID       string `json:"id"`
	Origin   string `json:"origin"`
	Name     string `json:"name"`
	SHA256   string `json:"sha256,omitempty"`
	Size     *int64 `json:"size,omitempty"`
	Plugin   string `json:"plugin,omitempty"`
	Site     string `json:"site,omitempty"`
	Sequence string `json:"sequence,omitempty"`
	Method   string `json:"method,omitempty"`
	Resume   *bool  `json:"resume,omitempty"`
	Parts    int    `json:"parts"`
	Priority int    `json:"priority"`
	Expires  int64  `json:"expires_ms"`
}

type proposal struct {
	PlanSummary
	principal string
	intent    download.Intent
	spec      download.Spec
}

func (s *Server) propose(r *http.Request, key digest, actor string, raw []byte) (int, any) {
	input := struct {
		download.Spec
		RequestedParts *int    `json:"parts"`
		RequestedName  *string `json:"name"`
		Plugin         string  `json:"plugin"`
		Site           string  `json:"site"`
	}{}
	preview := r.URL.Path == "/v1/plan"
	input.Priority = s.Settings.Priority
	required, optional := "url name", "parts priority sha256 size plugin site"
	if preview {
		required, optional = "url", optional+" name"
	}
	if !decode(raw, required, optional, &input) {
		return 400, nil
	}
	suggest := input.RequestedName == nil
	if suggest {
		input.Name = "download.bin"
	} else {
		input.Name = *input.RequestedName
	}
	if input.RequestedParts != nil {
		if *input.RequestedParts < 1 {
			return 400, nil
		}
		input.Parts = *input.RequestedParts
	}
	if input.Validate() != nil {
		return 400, nil
	}
	input.SHA256 = strings.ToLower(input.SHA256)
	u, _ := network.Parse(input.URL)
	if s.policy.Check(u) != nil {
		return 403, nil
	}
	p := &proposal{PlanSummary: PlanSummary{Origin: network.Origin(u), Plugin: input.Plugin, Site: input.Site, Priority: input.Priority}}
	if input.Plugin == "" {
		if input.Site != "" {
			return 400, nil
		}
		if input.Parts == 0 {
			input.Parts = s.Settings.Parts
		}
	} else {
		policy, installed := s.crawlers[input.Plugin]
		origin := s.Origins[input.Plugin]
		if installed {
			if !preview || input.Site != "" {
				return 403, nil
			}
			origin = policy.Origin
		}
		if input.Parts > 1 || !installed && origin == sampleOrigin || origin != p.Origin {
			return 403, nil
		}
		principal, m, out, err := s.resolve(r.Context(), actor, input.Plugin, input.Site, input.URL)
		s.reportStorage(err)
		if errors.Is(err, download.ErrDisk) {
			return 503, nil
		}
		if err != nil || out.Plan == nil {
			return 403, nil
		}
		plan := *out.Plan
		target, err := network.Parse(plan.URL)
		if err != nil || network.Origin(target) != p.Origin || len(m.Permissions.Origins) != 1 || s.policy.Check(target) != nil {
			return 403, nil
		}
		if plan.SHA256 != "" && input.SHA256 != "" && input.SHA256 != plan.SHA256 ||
			plan.Size != nil && input.Size != nil && *plan.Size != *input.Size {
			return 409, nil
		}
		if !suggest {
			plan.Name = input.Name
		}
		if input.SHA256 != "" {
			plan.SHA256 = input.SHA256
		}
		if input.Size != nil {
			plan.Size = input.Size
		}
		p.intent = download.Intent{Manifest: m, Plan: &plan}
		g, ok := s.grant(principal, input.Plugin)
		if installed {
			p.Sequence, p.Method, p.Resume = m.Source.Revision, plan.Method, &plan.Resume
			p.intent.Trust = s.Trust[fingerprint(policy)]
			g, ok = grantFor(m), p.intent.Trust != "" && s.live.Load().operator(principal)
		}
		if !ok || g.Plan(m, plan, time.Now()) != nil {
			return 403, nil
		}
		p.principal = principal
		input.URL, input.Name, input.Size, input.SHA256, input.Parts = plan.URL, plan.Name, plan.Size, plan.SHA256, plan.Connections
	}
	p.spec = input.Spec
	if !preview {
		return s.enqueue(p)
	}
	now := time.Now()
	session, ok := s.active(key, now)
	if !ok || r.Context().Err() != nil {
		return 403, nil
	}
	p.ID = rand.Text()
	p.Expires = min(now.Add(time.Minute).UnixMilli(), session.expires.UnixMilli())
	if plan := p.intent.Plan; plan != nil {
		p.Expires = min(p.Expires, plan.ExpiresMS)
	}
	p.Name, p.Size, p.SHA256, p.Parts = input.Name, input.Size, input.SHA256, input.Parts
	session.pending = p
	s.sessions[key] = session
	return 200, p
}

// dispatch holds the session lock until the immutable proposal is consumed and committed.
func (s *Server) confirm(key digest, raw []byte) (int, any) {
	var answer struct {
		ID      string
		Approve bool
	}
	if !decode(raw, "id approve", "", &answer) {
		return 400, nil
	}
	session := s.sessions[key]
	p := session.pending
	if p == nil || p.ID != answer.ID {
		return 409, nil
	}
	session.pending = nil
	s.sessions[key] = session
	if !answer.Approve {
		return 200, struct{}{}
	}
	u, err := network.Parse(p.spec.URL)
	if err != nil || network.Origin(u) != p.Origin || s.policy.Check(u) != nil || time.Now().UnixMilli() >= p.Expires {
		return 403, nil
	}
	return s.enqueue(p)
}

func (s *Server) enqueue(p *proposal) (int, any) {
	var job download.Job
	var err error
	switch {
	case p.intent.Plan != nil:
		job, err = s.db.AddPlan(p.principal, p.intent, p.Priority, p.Expires)
	case p.ID != "":
		job, err = s.db.AddConfirmed(p.spec, p.Expires)
	default:
		job, err = s.db.Add(p.spec)
	}
	s.reportStorage(err)
	if errors.Is(err, download.ErrCollision) {
		return 409, rejection("collision")
	}
	if errors.Is(err, download.ErrName) {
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
