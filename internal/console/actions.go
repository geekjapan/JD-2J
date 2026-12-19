package console

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/geekjapan/JD-2J/internal/broker"
	"github.com/geekjapan/JD-2J/internal/download"
	"github.com/geekjapan/JD-2J/internal/network"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/plugins/examples"
)

const sampleOrigin = "https://files.example"

var builtins = map[string]api.Plugin{
	"example-hoster":  examples.Hoster{Origin: sampleOrigin},
	"example-crawler": examples.Crawler{Origin: sampleOrigin},
}

// Request bodies are flat objects. Reject duplicate, differently cased and null fields.
func decode(raw []byte, required, optional string, out any) bool {
	if !utf8.Valid(raw) {
		return false
	}
	allowed := strings.Fields(required + " " + optional)
	dec := json.NewDecoder(bytes.NewReader(raw))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		i := slices.Index(allowed, key)
		if err != nil || !ok || i < 0 {
			return false
		}
		allowed = slices.Delete(allowed, i, i+1)
		v, err := dec.Token()
		_, delim := v.(json.Delim)
		text, _ := v.(string)
		if err != nil || v == nil || delim || strings.ContainsRune(text, utf8.RuneError) {
			return false
		}
	}
	for _, key := range strings.Fields(required) {
		if slices.Contains(allowed, key) {
			return false
		}
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') {
		return false
	}
	_, err := dec.Token()
	return err == io.EOF && json.Unmarshal(raw, out) == nil
}

func safe(job download.Job) download.Job {
	if job.Failure != "" {
		job.Failure = "transfer"
	}
	return job
}

func (s *Server) jobs() ([]download.Job, error) {
	jobs, err := s.db.List()
	for i, j := range jobs {
		jobs[i] = safe(j)
	}
	return jobs, err
}

func (s *Server) dispatch(r *http.Request, key digest, raw []byte) (int, any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.active(key, time.Now())
	if !ok {
		return 401, nil
	}
	actor := record.actor
	role := s.role(actor)
	path := r.URL.Path
	if r.Method == "GET" && path == "/v1/session" {
		return 200, map[string]string{"role": role, "actor": actor}
	}
	if r.Method == "POST" && path == "/v1/leave" {
		if !decode(raw, "", "", &struct{}{}) {
			return 400, nil
		}
		delete(s.sessions, key)
		return 200, struct{}{}
	}
	if role == "" {
		return 403, nil
	}
	if r.Method == "GET" {
		switch path {
		case "/v1/jobs":
			jobs, err := s.jobs()
			if err != nil {
				return 503, nil
			}
			return 200, jobs
		case "/v1/settings":
			return 200, map[string]any{"settings": s.Settings, "plugins": s.Plugins}
		case "/v1/admin":
			if role != "admin" {
				s.audit(actor, "admin", 403)
				return 403, nil
			}
			s.audit(actor, "admin", 200)
			return 200, map[string]any{"accounts": s.Accounts, "log": slices.Clone(s.log)}
		}
		return 404, nil
	}
	switch path {
	case "/v1/jobs", "/v1/control", "/v1/preview":
		ok = role == "operator" || role == "admin"
	case "/v1/accounts", "/v1/plugins", "/v1/settings":
		ok = role == "admin"
	default:
		return 404, nil
	}
	if !ok {
		s.audit(actor, path[4:], 403)
		return 403, nil
	}
	status, value := s.action(r, raw)
	s.audit(actor, path[4:], status)
	return status, value
}

func (s *Server) action(r *http.Request, raw []byte) (int, any) {
	c := s.config
	empty := struct{}{}
	switch r.URL.Path {
	case "/v1/jobs":
		spec := download.Spec{Priority: s.Settings.Priority, Parts: s.Settings.Parts}
		if !decode(raw, "url name", "parts priority sha256 size", &spec) || spec.Validate() != nil || spec.Parts == 0 {
			return 400, nil
		}
		u, _ := network.Parse(spec.URL)
		if s.policy.Check(u) != nil {
			return 403, nil
		}
		job, err := s.db.Add(spec)
		if errors.Is(err, download.ErrCollision) || errors.Is(err, download.ErrName) {
			return 409, nil
		}
		if err != nil {
			return 503, nil
		}
		return 201, safe(job)
	case "/v1/control":
		var input struct{ ID, Action string }
		if !decode(raw, "id action", "", &input) || input.ID == "" || len(input.ID) > 96 ||
			input.Action != "pause" && input.Action != "resume" && input.Action != "cancel" {
			return 400, nil
		}
		job, err := s.db.Control(input.ID, input.Action)
		if errors.Is(err, download.ErrState) {
			return 409, nil
		}
		if err != nil {
			return 503, nil
		}
		return 200, safe(job)
	case "/v1/settings":
		if !decode(raw, "parts priority notify", "", &c.Settings) {
			return 400, nil
		}
		return s.save(c), empty
	case "/v1/plugins":
		var input struct {
			ID      string
			Enabled bool
		}
		if !decode(raw, "id enabled", "", &input) || builtins[input.ID] == nil {
			return 400, nil
		}
		c.Plugins = maps.Clone(c.Plugins)
		c.Plugins[input.ID] = input.Enabled
		return s.save(c), empty
	case "/v1/accounts":
		var input struct{ Name, Role string }
		if !decode(raw, "name role", "", &input) || !account.MatchString(input.Name) {
			return 400, nil
		}
		c.Accounts = maps.Clone(c.Accounts)
		if input.Role == "remove" {
			if c.Accounts[input.Name] == "" {
				return 404, nil
			}
			delete(c.Accounts, input.Name)
		} else {
			c.Accounts[input.Name] = input.Role
		}
		if status := s.save(c); status != 200 {
			return status, nil
		}
		for key, record := range s.sessions {
			if record.actor == input.Name {
				delete(s.sessions, key)
			}
		}
		return 200, empty
	case "/v1/preview":
		var input struct{ ID string }
		if !decode(raw, "id", "", &input) {
			return 400, nil
		}
		p := builtins[input.ID]
		if p == nil || !s.Plugins[input.ID] {
			return 403, nil
		}
		m := p.Manifest()
		request := api.Request{API: api.Version, Method: m.Methods[0], URL: sampleOrigin + "/item/alpha"}
		result, err := broker.Execute(r.Context(), p, request, func() api.Grant {
			return api.Grant{Pinned: m.Digest(), User: m.Permissions, System: m.Permissions, Limits: m.Limits}
		})
		if err != nil || result.Plan == nil {
			return 422, nil
		}
		return 200, map[string]any{"name": result.Plan.Name, "links": len(result.Links)}
	}
	return 404, nil
}
