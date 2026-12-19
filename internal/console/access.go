// Package console serves the same queue to the web view, browser and CLI.
package console

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/geekjapan/JD-2J/internal/download"
	"github.com/geekjapan/JD-2J/internal/network"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

type Settings struct {
	Parts    int  `json:"parts"`
	Priority int  `json:"priority"`
	Notify   bool `json:"notify"`
}

type config struct {
	Settings Settings          `json:"settings"`
	Accounts map[string]string `json:"accounts"`
	Plugins  map[string]bool   `json:"plugins"`
}

type Entry struct {
	When   int64  `json:"time_ms"`
	Actor  string `json:"actor"`
	Action string `json:"action"`
	Status int    `json:"status"`
}

type session struct {
	code, actor string
	expires     time.Time
}

type digest = [sha256.Size]byte

type Server struct {
	db     *download.Engine
	policy network.Policy
	origin string
	assets http.Handler
	mu     sync.Mutex
	config
	sessions map[digest]session
	log      []Entry
	window   time.Time
	count    int
	streams  chan struct{}
}

var account = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,23}$`)
var errConfig = errors.New("invalid console configuration")

func (c config) role(name string) string {
	switch name {
	case "admin", "operator", "reader":
		return name
	}
	return c.Accounts[name]
}

func (c config) validate() bool {
	p := c.Settings
	if p.Parts < 1 || p.Parts > 16 || p.Priority < -10 || p.Priority > 10 ||
		c.Accounts == nil || len(c.Accounts) > 64 || len(c.Plugins) != len(builtins) {
		return false
	}
	for id := range c.Plugins {
		if builtins[id] == nil {
			return false
		}
	}
	for name, role := range c.Accounts {
		if !account.MatchString(name) || name == "admin" || name == "reader" || name == "operator" ||
			role != "operator" && role != "reader" {
			return false
		}
	}
	return true
}

func New(db *download.Engine, origin, fixture string, assets http.Handler) (*Server, error) {
	if _, err := Endpoint(origin); err != nil {
		return nil, err
	}
	s := &Server{db: db, origin: origin, policy: network.Policy{FixtureOrigin: fixture}, assets: assets, sessions: make(map[digest]session), streams: make(chan struct{}, 8)}
	raw, err := db.ConsoleSettings()
	if err != nil {
		return nil, err
	}
	if raw == nil {
		s.config = config{Settings{Parts: 1, Notify: true}, make(map[string]string), make(map[string]bool)}
		for k := range builtins {
			s.Plugins[k] = false
		}
	} else {
		s.config, err = api.Decode[config](raw)
		if err != nil || !s.config.validate() {
			return nil, errConfig
		}
	}
	return s, nil
}

func (s *Server) audit(actor, action string, status int) {
	if len(s.log) == 100 {
		s.log = s.log[1:]
	}
	s.log = append(s.log, Entry{time.Now().UnixMilli(), actor, action, status})
}

func (s *Server) save(c config) int {
	if !c.validate() {
		return 400
	}
	data, err := json.Marshal(c)
	if err != nil || s.db.SaveConsoleSettings(data) != nil {
		return 503
	}
	s.config = c
	return 200
}

type Pair struct {
	Code  string `json:"code"`
	Token string `json:"token"`
}

func (s *Server) pair(now time.Time) (Pair, bool) {
	used := make(map[string]bool)
	for key, record := range s.sessions {
		if !record.expires.After(now) {
			delete(s.sessions, key)
		} else {
			used[record.code] = true
		}
	}
	if len(s.sessions) >= 32 {
		return Pair{}, false
	}
	p := Pair{Token: rand.Text()}
	for p.Code == "" || used[p.Code] {
		p.Code = rand.Text()[:10]
	}
	s.sessions[sha256.Sum256([]byte(p.Token))] = session{code: p.Code, expires: now.Add(2 * time.Minute)}
	return p, true
}

// Command accepts grants only from the daemon's controlling terminal, never over HTTP.
func (s *Server) Command(line string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	args := strings.Fields(line)
	if len(args) == 2 && args[0] == "revoke" || len(args) == 3 && args[0] == "grant" && s.role(args[2]) != "" {
		now := time.Now()
		for key, record := range s.sessions {
			if args[1] != record.code || !record.expires.After(now) {
				continue
			}
			if args[0] == "revoke" {
				delete(s.sessions, key)
			} else if record.actor == "" {
				record.actor = args[2]
				record.expires = now.Add(8 * time.Hour)
				s.sessions[key] = record
			} else {
				break
			}
			s.audit("console", args[0], 200)
			return true
		}
	}
	s.audit("console", "rejected", 403)
	return false
}

func (s *Server) active(key digest, now time.Time) (session, bool) {
	record, ok := s.sessions[key]
	return record, ok && now.Before(record.expires)
}
