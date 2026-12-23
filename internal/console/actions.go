package console

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/geekjapan/JD-2J/internal/download"
)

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
	if job.Failure != "" && job.Failure != "expired" {
		job.Failure = "transfer"
	}
	return job
}

func (s *Server) jobs() ([]download.Job, error) {
	jobs, err := s.db.List()
	return s.safeJobs(jobs, err), err
}

func (s *Server) safeJobs(jobs []download.Job, err error) []download.Job {
	s.reportStorage(err)
	for i, j := range jobs {
		jobs[i] = safe(j)
	}
	return jobs
}

func (s *Server) queue() (download.Queue, error) {
	q, err := s.db.Queue()
	q.Jobs = s.safeJobs(q.Jobs, err)
	return q, err
}

func (s *Server) dispatch(r *http.Request, key digest, raw []byte) (int, any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped() || r.Context().Err() != nil {
		return http.StatusServiceUnavailable, nil
	}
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
		s.audit(actor, "leave", 200)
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
		case "/v1/queue":
			q, err := s.queue()
			if err != nil {
				return 503, nil
			}
			return 200, q
		case "/v1/settings":
			return 200, s.display(role)
		case "/v1/admin":
			if role != "admin" {
				s.audit(actor, "admin", 403)
				return 403, nil
			}
			s.audit(actor, "admin", 200)
			accounts := make(map[string]string, len(s.Accounts))
			for name, user := range s.Accounts {
				accounts[name] = user.Role
			}
			return 200, map[string]any{"accounts": accounts, "log": slices.Clone(s.log)}
		}
		if id, ok := strings.CutPrefix(path, "/v1/queue/older/"); ok {
			page, err := s.db.Older(id)
			if errors.Is(err, download.ErrState) {
				return 404, nil
			}
			page.Jobs = s.safeJobs(page.Jobs, err)
			if err != nil {
				return 503, nil
			}
			return 200, page
		}
		return 404, nil
	}
	switch path {
	case "/v1/jobs", "/v1/control", "/v1/preview", "/v1/plan", "/v1/confirm":
		ok = role == "operator" || role == "admin"
	case "/v1/accounts", "/v1/sites", "/v1/plugins", "/v1/settings":
		ok = role == "admin"
	default:
		return 404, nil
	}
	if !ok {
		s.audit(actor, path[4:], 403)
		return 403, nil
	}
	status, value := s.action(r, key, actor, raw)
	s.audit(actor, path[4:], status)
	return status, value
}

func (s *Server) action(r *http.Request, key digest, actor string, raw []byte) (int, any) {
	c := s.config
	empty := struct{}{}
	switch r.URL.Path {
	case "/v1/jobs", "/v1/plan":
		return s.propose(r, key, actor, raw)
	case "/v1/confirm":
		return s.confirm(key, raw)
	case "/v1/control":
		var input struct{ ID, Action string }
		if !decode(raw, "id action", "", &input) || input.ID == "" || len(input.ID) > 96 ||
			input.Action != "pause" && input.Action != "resume" && input.Action != "cancel" {
			return 400, nil
		}
		job, err := s.db.Control(input.ID, input.Action)
		s.reportStorage(err)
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
		return s.changePlugin(raw), empty
	case "/v1/sites":
		return s.changeSite(raw), empty
	case "/v1/accounts":
		var input struct{ Name, Role string }
		if !decode(raw, "name role", "", &input) || !account.MatchString(input.Name) {
			return 400, nil
		}
		c.Accounts = maps.Clone(c.Accounts)
		if input.Role == "remove" {
			if c.Accounts[input.Name].ID == "" {
				return 404, nil
			}
			delete(c.Accounts, input.Name)
		} else {
			c.Accounts[input.Name] = profile{"a" + rand.Text(), input.Role}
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
		if !s.Plugins[input.ID] {
			return 403, nil
		}
		_, _, result, err := s.resolve(r.Context(), actor, input.ID, "", s.Origins[input.ID]+"/item/alpha")
		if err != nil || result.Plan == nil {
			return 422, nil
		}
		return 200, map[string]any{"name": result.Plan.Name, "links": len(result.Links)}
	}
	return 404, nil
}
