package console

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/geekjapan/JD-2J/internal/download"
	"github.com/geekjapan/JD-2J/internal/update"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/tests/linkfixture"
)

func TestInstalledCrawler(t *testing.T) {
	for _, runtime := range []string{"dsl", "wasm"} {
		t.Run(runtime, func(t *testing.T) { installedTransfer(t, runtime) })
	}
}

func installedTransfer(t *testing.T, runtime string) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	var requests atomic.Int32
	started := make(chan struct{})
	redirect, release := make(chan struct{}), make(chan struct{})
	cancelling, released := make(chan struct{}), make(chan struct{})
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		path := "/v1/alpha"
		if n == 3 {
			path = "/v3/alpha"
		} else if n == 4 {
			path = "/v4/alpha"
		} else if n == 5 {
			path = "/v6/alpha"
		}
		if r.URL.Path != path || r.Method != "GET" || r.Header.Get("Range") != "" || r.Header.Get("Cookie") != "" {
			t.Error("unapproved request")
		}
		if n == 3 {
			close(redirect)
			select {
			case <-ctx.Done():
			case <-release:
			}
			http.Redirect(w, r, "/v1/alpha", http.StatusFound)
			return
		}
		if n == 4 {
			close(cancelling)
			select {
			case <-ctx.Done():
			case <-released:
			}
			http.Redirect(w, r, "/v4/alpha", http.StatusFound)
			return
		}
		w.Header().Set("Content-Length", "5")
		w.Header().Set("ETag", `"v1"`)
		if n == 1 {
			w.Write([]byte("st"))
			w.(http.Flusher).Flush()
			close(started)
			select {
			case <-ctx.Done():
			case <-r.Context().Done():
			}
			return
		}
		w.Write([]byte("ready"))
	}))
	defer source.Close()
	defer cancel()
	roots := x509.NewCertPool()
	roots.AddCert(source.Certificate())
	dir := privateDir(t)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p := update.Policy{Plugin: "test-link", Runtime: runtime, Origin: source.URL, Key: pub}
	pin := fmt.Sprintf("%s,%s,%x", p.Slot(), p.Origin, p.Key)
	open := func(raw string) *Server {
		var s *Server
		db, err := download.Open(dir, download.Options{FixtureOrigin: p.Origin, FixtureRoots: roots,
			Authority: func(subject string, x download.Intent, current download.Lookup) (api.Grant, error) {
				return s.authorize(subject, x, current)
			}})
		if err != nil {
			t.Fatal(err)
		}
		s, err = New(db, local, p.Origin, nil)
		if err != nil {
			t.Fatal(err)
		}
		pins := make(map[string]update.Policy)
		if raw != "" && (pinCrawler(pins, raw) != nil || pinCrawler(pins, raw) == nil) {
			t.Fatal("pin")
		}
		if err := s.configureCrawlers(pins); err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open(pin)
	defer func() { s.db.Close() }()
	token := pair(t, s, "operator").Token
	input := fmt.Sprintf(`{"url":%q,"plugin":%q,"name":"result.bin","size":5,"sha256":%q}`, p.Origin+"/item/alpha", p.Slot(), api.Sum([]byte("ready")))
	call(t, s, token, "plan", input, 403)
	signed := func(seq, rev, rollback int) []byte {
		t.Helper()
		raw, err := linkfixture.Sign(p, key, seq, rev, rollback, 40)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	install := func(seq, rev, rollback int) {
		raw := signed(seq, rev, rollback)
		if err := p.Install(ctx, s.db, raw, update.ReleaseTrust{SHA256: api.Sum(raw)}); err != nil {
			t.Fatal(err)
		}
	}
	install(1, 1, 0)
	settings := string(call(t, s, token, "settings", "", 200))
	if !strings.Contains(settings, p.Slot()) || strings.Contains(settings, fmt.Sprintf("%x", p.Key)) {
		t.Fatal("catalog")
	}
	call(t, s, token, "jobs", input, 403)
	call(t, s, token, "plan", input[:len(input)-1]+`,"site":"other"}`, 403)
	call(t, s, token, "plan", input[:len(input)-1]+`,"parts":2}`, 403)
	call(t, s, token, "plan", strings.Replace(input, "/item/", "/other/", 1), 403)
	plan := preparePlan(t, s, token, input)
	if plan.Sequence != "1" || plan.Method != "GET" || plan.Resume == nil || *plan.Resume || plan.Origin != p.Origin || plan.Parts != 1 || plan.Expires > time.Now().Add(40*time.Second).UnixMilli() {
		t.Fatal("unbounded plan")
	}
	call(t, s, token, "confirm", decision(plan, false), 200)
	call(t, s, token, "confirm", decision(plan, true), 409)
	plan = preparePlan(t, s, token, input)
	install(2, 2, 0)
	call(t, s, token, "confirm", decision(plan, true), 403)
	plan = preparePlan(t, s, token, input)
	install(3, 1, 2)
	call(t, s, token, "confirm", decision(plan, true), 403)
	bad := signed(4, 3, 0)
	bad[0] ^= 1
	if p.Install(ctx, s.db, bad, update.ReleaseTrust{}) == nil {
		t.Fatal("bad signature")
	}
	expired, err := linkfixture.Sign(p, key, 4, 3, 0, -1)
	if err != nil || p.Install(ctx, s.db, expired, update.ReleaseTrust{}) != api.Expired {
		t.Fatal("expired package accepted")
	}
	plan = preparePlan(t, s, token, input)
	if jobs, err := s.db.List(); err != nil || len(jobs) != 0 || requests.Load() != 0 || plan.Sequence != "3" {
		t.Fatal("premature transfer or stale rollback")
	}
	confirm := func(plan proposal) download.Job {
		var job download.Job
		if json.Unmarshal(call(t, s, token, "confirm", decision(plan, true), 201), &job) != nil || job.Parts != 1 {
			t.Fatal("confirmation")
		}
		call(t, s, token, "confirm", decision(plan, true), 409)
		return job
	}
	job := confirm(plan)
	result := make(chan error, 1)
	go func() { result <- s.db.Run(ctx, job.ID) }()
	select {
	case <-started:
	case err := <-result:
		t.Fatal("first request", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err = s.db.Control(job.ID, "pause"); err != nil {
		t.Fatal(err)
	}
	if err = <-result; err != nil {
		t.Fatal(err)
	}
	if paused, err := s.db.Get(job.ID); err != nil || paused.State != "paused" {
		t.Fatal("not paused")
	}
	if err = s.db.Close(); err != nil {
		t.Fatal(err)
	}
	s = open(pin)
	if _, err = s.db.Control(job.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	if err = s.db.Run(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "result.bin"))
	if err != nil || string(data) != "ready" || requests.Load() != 2 {
		t.Fatal("did not restart from byte zero")
	}
	token = pair(t, s, "operator").Token
	for i, next := range []string{pin, "", fmt.Sprintf("%s,%s,%x", p.Slot(), p.Origin, make([]byte, 32))} {
		raw := strings.Replace(input, "result.bin", fmt.Sprintf("stale%d.bin", i), 1)
		old := confirm(preparePlan(t, s, token, raw))
		if i == 0 {
			install(4, 3, 0)
		}
		if err = s.db.Close(); err != nil {
			t.Fatal(err)
		}
		s = open(next)
		if s.db.Run(ctx, old.ID) == nil || requests.Load() != 2 {
			t.Fatal("stale plan sent")
		}
		if err = s.db.Close(); err != nil {
			t.Fatal(err)
		}
		s = open(pin)
		if _, err := s.db.Control(old.ID, "resume"); err != nil {
			t.Fatal(err)
		}
		if s.db.Run(ctx, old.ID) == nil || requests.Load() != 2 {
			t.Fatal("restored pin revived stale approval")
		}
		token = pair(t, s, "operator").Token
	}
	// Updating while the response is in flight must block the redirect.
	job = confirm(preparePlan(t, s, token, strings.Replace(input, "result.bin", "redirect.bin", 1)))
	go func() { result <- s.db.Run(ctx, job.ID) }()
	select {
	case <-redirect:
	case err := <-result:
		t.Fatal("redirect", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	install(5, 4, 0)
	close(release)
	if err := <-result; err == nil || requests.Load() != 3 {
		t.Fatal("redirect used revoked plan")
	}
	job = confirm(preparePlan(t, s, token, strings.Replace(input, "result.bin", "cancel.bin", 1)))
	go func() { result <- s.db.Run(ctx, job.ID) }()
	select {
	case <-cancelling:
	case err := <-result:
		t.Fatal("cancel gate", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err = s.db.Control(job.ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	close(released)
	if err := <-result; err != nil || requests.Load() != 4 {
		t.Fatal("redirect after cancellation", err)
	}
	if job, err := s.db.Get(job.ID); err != nil || job.State != "cancelled" {
		t.Fatal("cancellation not durable")
	}
	if runtime == "dsl" {
		short, err := linkfixture.Sign(p, key, 6, 5, 0, 2)
		if err != nil || p.Install(ctx, s.db, short, update.ReleaseTrust{}) != nil {
			t.Fatal("short-lived package")
		}
		approved := confirm(preparePlan(t, s, token, strings.Replace(input, "result.bin", "queued.bin", 1)))
		pending := preparePlan(t, s, token, strings.Replace(input, "result.bin", "pending.bin", 1))
		<-time.After(time.Until(time.UnixMilli(pending.Expires)))
		call(t, s, token, "confirm", decision(pending, true), 403)
		call(t, s, token, "plan", input, 403)
		if s.db.Run(ctx, approved.ID) == nil || requests.Load() != 4 {
			t.Fatal("expired package sent")
		}
	}

	// A key change preserves the payload, but consumes a new sequence and trust epoch.
	install(7, 6, 0)
	queued := confirm(preparePlan(t, s, token, strings.Replace(input, "result.bin", "old-key.bin", 1)))
	pending := preparePlan(t, s, token, strings.Replace(input, "result.bin", "old-pending.bin", 1))
	next := p
	nextPub, nextKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	next.Key = nextPub
	rotated, err := linkfixture.Sign(next, nextKey, 8, 6, 0, 40)
	if err != nil {
		t.Fatal(err)
	}
	if err = next.Install(ctx, s.db, rotated, update.ReleaseTrust{SHA256: api.Sum(rotated), PreviousKey: p.Key}); err != nil {
		t.Fatal(err)
	}
	call(t, s, token, "confirm", decision(pending, true), 403)
	call(t, s, token, "plan", input, 403)
	if err = s.db.Close(); err != nil {
		t.Fatal(err)
	}
	s = open(fmt.Sprintf("%s,%s,%x", next.Slot(), next.Origin, next.Key))
	if s.db.Run(ctx, queued.ID) == nil || requests.Load() != 4 {
		t.Fatal("stale key sent a request")
	}
	token = pair(t, s, "operator").Token
	fresh := confirm(preparePlan(t, s, token, strings.Replace(input, "result.bin", "new-key.bin", 1)))
	if err = s.db.Run(ctx, fresh.ID); err != nil || requests.Load() != 5 {
		t.Fatal("new key transfer", err)
	}
	data, err = os.ReadFile(filepath.Join(dir, "new-key.bin"))
	if err != nil || string(data) != "ready" {
		t.Fatal("rotated output", err)
	}
}

func TestInvalidCrawlerPin(t *testing.T) {
	key := strings.Repeat("af", 32)
	for _, raw := range []string{"", "x,https://files.example," + key, "x.dsl,http://files.example," + key, "x.wasm,https://files.example/path," + key, "x.dsl,https://files.example," + key[:62], "x.dsl,https://files.example," + key + ",extra"} {
		if pinCrawler(map[string]update.Policy{}, raw) == nil {
			t.Fatal("invalid crawler pin")
		}
	}
}
