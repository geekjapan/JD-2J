package console

import (
	"bytes"
	"crypto/sha256"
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
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

func preparePlan(t *testing.T, s *Server, token, raw string) proposal {
	t.Helper()
	var p proposal
	body := call(t, s, token, "plan", raw, 200)
	if json.Unmarshal(body, &p) != nil || p.ID == "" || p.Name == "" || p.Origin == "" ||
		p.Expires <= time.Now().UnixMilli() || p.Expires > time.Now().Add(time.Minute).UnixMilli() ||
		bytes.Contains(body, []byte("signed")) || bytes.Contains(body, []byte("url")) {
		t.Fatal("invalid or sensitive proposal")
	}
	return p
}

func decision(p proposal, approve bool) string {
	return fmt.Sprintf(`{"id":%q,"approve":%t}`, p.ID, approve)
}

func TestPlanSessionBoundary(t *testing.T) {
	s := testServer(t, local)
	op, second, view := pair(t, s, "operator"), pair(t, s, "operator"), pair(t, s, "reader")
	call(t, s, view.Token, "plan", sample, 403)
	call(t, s, op.Token, "plan", `{"url":"http://127.0.0.1/admin"}`, 403)
	call(t, s, op.Token, "plan", `{"url":"https://download.invalid/file","name":"../a"}`, 400)
	call(t, s, op.Token, "plan", `{"url":"https://download.invalid/file","name":""}`, 400)
	call(t, s, op.Token, "plan", `{"url":"https://download.invalid/file","parts":17}`, 400)
	p := preparePlan(t, s, op.Token, sample)
	if p.Name != "a.bin" || p.Origin != "https://download.invalid" || p.Parts != 1 || p.Size != nil || p.SHA256 != "" {
		t.Fatal("unexpected plan")
	}
	yes := decision(p, true)
	call(t, s, view.Token, "confirm", yes, 403)
	call(t, s, second.Token, "confirm", yes, 409)
	for _, extra := range []string{`,"name":"other.bin"`, `,"url":"https://other.invalid/other"`, `,"approve":true`, `,"size":0`} {
		call(t, s, op.Token, "confirm", yes[:len(yes)-1]+extra+"}", 400)
	}
	forged := request(local, op.Token, "confirm", yes)
	forged.Header.Set("Origin", "https://other.invalid")
	check(t, s, forged, 403)
	call(t, s, op.Token, "confirm", decision(p, false), 200)
	call(t, s, op.Token, "confirm", yes, 409)
	p = preparePlan(t, s, op.Token, sample)
	replacement := preparePlan(t, s, op.Token, `{"url":"https://other.invalid/not-exposed"}`)
	if replacement.Name != "download.bin" || replacement.ID == p.ID {
		t.Fatal("proposal replacement")
	}
	call(t, s, op.Token, "confirm", decision(p, true), 409)
	key := sha256.Sum256([]byte(op.Token))
	s.sessions[key].pending.Expires = time.Now().UnixMilli()
	call(t, s, op.Token, "session", "", 200)
	if stale := s.sessions[key].pending; stale == nil || stale.spec.URL != "" || stale.intent.Plan != nil {
		t.Fatal("retained expired target")
	}
	call(t, s, op.Token, "confirm", decision(replacement, true), 403)
	call(t, s, op.Token, "confirm", decision(replacement, true), 409)
	p = preparePlan(t, s, op.Token, sample)
	if !s.Command("revoke " + op.Code) {
		t.Fatal("revoke")
	}
	call(t, s, op.Token, "confirm", decision(p, true), 401)
	if jobs, err := s.db.List(); err != nil || len(jobs) != 0 {
		t.Fatal("registered without approval")
	}
	log, _ := json.Marshal(s.log)
	for _, hidden := range []string{"a.bin", "PRIVATE", "download.invalid", "not-exposed", p.ID, replacement.ID} {
		if strings.Contains(string(log), hidden) {
			t.Fatal("plan leaked to audit")
		}
	}
}

func TestPlanConcurrentConfirmation(t *testing.T) {
	s := testServer(t, local)
	p := pair(t, s, "operator")
	plan := preparePlan(t, s, p.Token, sample)
	const attempts = 12
	status := make(chan int, attempts)
	for range attempts {
		go func() {
			w := httptest.NewRecorder()
			s.ServeHTTP(w, request(local, p.Token, "confirm", decision(plan, true)))
			status <- w.Code
		}()
	}
	accepted := 0
	for range attempts {
		switch <-status {
		case 201:
			accepted++
		case 409:
		default:
			t.Fatal("unexpected approval response")
		}
	}
	jobs, err := s.db.List()
	if accepted != 1 || err != nil || len(jobs) != 1 || jobs[0].Name != plan.Name {
		t.Fatal("expected exactly one job")
	}
	clash := preparePlan(t, s, p.Token, sample)
	call(t, s, p.Token, "confirm", decision(clash, true), 409)
	call(t, s, p.Token, "confirm", decision(clash, true), 409)
}

func TestResolvedPlanRevocation(t *testing.T) {
	var calls atomic.Int32
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/file/alpha" {
			t.Error("wrong target")
			w.WriteHeader(400)
			return
		}
		w.Write([]byte("ready"))
	}))
	defer source.Close()
	s := boundServer(t, local, source.URL)
	admin, op := pair(t, s, "admin"), pair(t, s, "operator")
	raw := fmt.Sprintf(`{"url":%q,"plugin":"example-hoster","size":5,"sha256":%q}`, source.URL+"/item/alpha", api.Sum([]byte("ready")))
	enable := fmt.Sprintf(`{"id":"example-hoster","enabled":true,"origin":%q}`, source.URL)
	call(t, s, op.Token, "plan", raw, 403)
	call(t, s, admin.Token, "plugins", enable, 200)
	p := preparePlan(t, s, op.Token, raw)
	if p.Name != "example.bin" || p.Plugin != hoster || p.Origin != source.URL || p.Size == nil || *p.Size != 5 || p.SHA256 != api.Sum([]byte("ready")) {
		t.Fatal("incomplete plan")
	}
	call(t, s, admin.Token, "plugins", `{"id":"example-hoster","enabled":false}`, 200)
	call(t, s, admin.Token, "plugins", enable, 200)
	call(t, s, op.Token, "confirm", decision(p, true), 409)
	call(t, s, admin.Token, "sites", `{"name":"library","plugin":"example-hoster"}`, 200)
	withSite := preparePlan(t, s, op.Token, raw[:len(raw)-1]+`,"site":"library"}`)
	call(t, s, admin.Token, "sites", `{"name":"library","plugin":"remove"}`, 200)
	call(t, s, admin.Token, "sites", `{"name":"library","plugin":"example-hoster"}`, 200)
	call(t, s, op.Token, "confirm", decision(withSite, true), 409)
	if jobs, err := s.db.List(); err != nil || len(jobs) != 0 || calls.Load() != 0 {
		t.Fatal("unapproved resolver side effect")
	}
	p = preparePlan(t, s, op.Token, raw)
	var job download.Job
	if json.Unmarshal(call(t, s, op.Token, "confirm", decision(p, true), 201), &job) != nil || job.Name != p.Name || job.Parts != p.Parts {
		t.Fatal("mismatched plan")
	}
	if err := s.db.Run(t.Context(), job.ID); err != nil || calls.Load() != 1 {
		t.Fatal("approved transfer", err)
	}
	call(t, s, admin.Token, "plugins", strings.Replace(enable, hoster, crawler, 1), 200)
	raw = strings.Replace(raw, hoster, crawler, 1)
	p = preparePlan(t, s, op.Token, raw[:len(raw)-1]+`,"name":"crawl.bin"}`)
	if p.Plugin != crawler || p.Name != "crawl.bin" || p.Origin != source.URL || calls.Load() != 1 {
		t.Fatal("crawler preview")
	}
	if json.Unmarshal(call(t, s, op.Token, "confirm", decision(p, true), 201), &job) != nil || job.Name != p.Name {
		t.Fatal("crawler confirmation")
	}
	if err := s.db.Run(t.Context(), job.ID); err != nil || calls.Load() != 2 {
		t.Fatal("approved crawler transfer", err)
	}
}

func TestConfirmedRestartAndIntegrity(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/expected", 302)
			return
		}
		w.Write([]byte("ready"))
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	dir := privateDir(t)
	newServer := func() *Server {
		db, err := download.Open(dir, download.Options{FixtureOrigin: server.URL, FixtureRoots: roots})
		if err != nil {
			t.Fatal(err)
		}
		s, err := New(db, local, server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := newServer()
	token := pair(t, s, "operator").Token
	var valid, corrupt download.Job
	for _, job := range []*download.Job{&valid, &corrupt} {
		name, digest := "valid.bin", api.Sum([]byte("ready"))
		if job == &corrupt {
			name, digest = "bad.bin", api.Sum([]byte("wrong"))
		}
		p := preparePlan(t, s, token, fmt.Sprintf(`{"url":%q,"name":%q,"size":5,"sha256":%q}`, server.URL+"/redirect", name, digest))
		if json.Unmarshal(call(t, s, token, "confirm", decision(p, true), 201), job) != nil {
			t.Fatal("job")
		}
	}
	taken := filepath.Join(dir, "keep.bin")
	if err := os.WriteFile(taken, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	p := preparePlan(t, s, token, fmt.Sprintf(`{"url":%q,"name":"keep.bin"}`, server.URL))
	call(t, s, token, "confirm", decision(p, true), 409)
	pending := preparePlan(t, s, token, fmt.Sprintf(`{"url":%q}`, server.URL))
	if attempts.Load() != 0 || s.db.Close() != nil {
		t.Fatal("premature I/O or close failure")
	}
	s = newServer()
	defer s.db.Close()
	call(t, s, token, "confirm", decision(pending, true), 401)
	call(t, s, pair(t, s, "operator").Token, "confirm", decision(pending, true), 409)
	if err := s.db.Run(t.Context(), valid.ID); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "valid.bin")); err != nil || string(data) != "ready" {
		t.Fatal("resume", err)
	}
	_ = s.db.Run(t.Context(), corrupt.ID)
	if j, err := s.db.Get(corrupt.ID); err != nil || j.State != "failed" {
		t.Fatal("corruption accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "bad.bin")); !os.IsNotExist(err) {
		t.Fatal("published corrupt data")
	}
	if data, err := os.ReadFile(taken); err != nil || string(data) != "original" {
		t.Fatal("clobbered existing file")
	}
}
