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
	"sync/atomic"
	"time"

	"github.com/geekjapan/JD-2J/internal/download"
	"github.com/geekjapan/JD-2J/internal/network"
	"github.com/geekjapan/JD-2J/internal/update"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

type Settings struct {
	Parts    int  `json:"parts"`
	Priority int  `json:"priority"`
	Notify   bool `json:"notify"`
}

type profile struct {
	ID   string `json:"id"`
	Role string `json:"role"`
}

type config struct {
	Settings Settings           `json:"settings"`
	Accounts map[string]profile `json:"accounts"`
	Sites    map[string]site    `json:"sites"`
	Origins  map[string]string  `json:"origins"`
	Plugins  map[string]bool    `json:"plugins"`
	Trust    map[string]string  `json:"crawler_trust,omitempty"`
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
	rate        rateWindow
	pending     *proposal
}

type digest = [sha256.Size]byte

type Server struct {
	db            *download.Engine
	policy        network.Policy
	origin        string
	assets        http.Handler
	stopping      <-chan struct{}
	onDiskFailure func()
	mu            sync.Mutex
	config
	live     atomic.Pointer[catalog]
	crawlers map[string]update.Policy
	sessions map[digest]session
	log      []Entry
	guest    rateWindow
	streams  chan struct{}
}

func (s *Server) reportStorage(err error) {
	if s.onDiskFailure != nil && errors.Is(err, download.ErrDisk) {
		s.onDiskFailure()
	}
}

func (s *Server) stopped() bool {
	select {
	case <-s.stopping:
		return true
	default:
		return false
	}
}

var account = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,23}$`)
var privateID = regexp.MustCompile(`^[ar][A-Z2-7]{26}$`)
var errConfig = errors.New("invalid console configuration")

func (c config) role(name string) string {
	switch name {
	case "admin", "operator", "reader":
		return name
	}
	return c.Accounts[name].Role
}

func (c config) validate() bool {
	p := c.Settings
	if p.Parts < 1 || p.Parts > 16 || p.Priority < -10 || p.Priority > 10 ||
		c.Accounts == nil || len(c.Accounts) > 64 || len(c.Plugins) != 2 {
		return false
	}
	for fingerprint, epoch := range c.Trust {
		if len(fingerprint) != 64 || !privateID.MatchString(epoch) {
			return false
		}
	}
	for id := range c.Plugins {
		if id != hoster && id != crawler {
			return false
		}
	}
	seen := make(map[string]bool)
	for name, user := range c.Accounts {
		if !privateID.MatchString(user.ID) || seen[user.ID] {
			return false
		}
		seen[user.ID] = true
		role := user.Role
		if !account.MatchString(name) || name == "console" || name == "admin" || name == "reader" || name == "operator" ||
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
		s.config = config{Settings: Settings{Parts: 1, Notify: true}, Accounts: map[string]profile{}, Plugins: map[string]bool{hoster: false, crawler: false}, Origins: map[string]string{hoster: sampleOrigin, crawler: sampleOrigin}, Sites: map[string]site{}}
	} else {
		s.config, err = api.Decode[config](raw)
		if err != nil {
			return nil, errConfig
		}
	}
	set, err := s.prepare(s.config)
	if err != nil {
		return nil, err
	}
	s.live.Store(set)
	return s, nil
}

func (s *Server) audit(actor, action string, status int) {
	if len(s.log) == 100 {
		s.log = s.log[1:]
	}
	s.log = append(s.log, Entry{time.Now().UnixMilli(), actor, action, status})
}

func (s *Server) save(c config) int {
	set, err := s.prepare(c)
	if err != nil {
		return 400
	}
	data, err := json.Marshal(c)
	if err != nil {
		return 503
	}
	if err := s.db.SaveConsoleSettings(data); err != nil {
		s.reportStorage(err)
		return 503
	}
	s.config = c
	s.live.Store(set)
	for key, session := range s.sessions {
		if session.pending != nil && session.pending.intent.Plan != nil {
			session.pending = nil
			s.sessions[key] = session
		}
	}
	return 200
}

type Pair struct {
	Code  string `json:"code"`
	Token string `json:"token"`
}

type rateWindow struct {
	start time.Time
	count int
}

func (w *rateWindow) allow(now time.Time, limit int) bool {
	if now.Sub(w.start) >= time.Second {
		w.start, w.count = now, 0
	}
	if w.count >= limit {
		return false
	}
	w.count++
	return true
}

func (s *Server) admit(key digest, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.active(key, now)
	if !ok {
		return s.guest.allow(now, 120)
	}
	if !record.rate.allow(now, 30) {
		return false
	}
	s.sessions[key] = record
	return true
}

func (s *Server) pair(now time.Time) (Pair, bool) {
	pending := 0
	used := make(map[string]bool)
	for key, record := range s.sessions {
		if !record.expires.After(now) {
			delete(s.sessions, key)
		} else {
			used[record.code] = true
			if record.actor == "" {
				pending++
			}
		}
	}
	if pending >= 16 || len(s.sessions) >= 32 {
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
	if s.stopped() {
		return false
	}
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
	if p := record.pending; p != nil && p.spec.URL != "" && now.UnixMilli() >= p.Expires {
		// Retain only the ID and deadline for the first late confirmation.
		record.pending = &proposal{PlanSummary: PlanSummary{ID: p.ID, Expires: p.Expires}}
		s.sessions[key] = record
	}
	return record, ok && now.Before(record.expires)
}
