package console

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/geekjapan/JD-2J/frontend/web"
	"github.com/geekjapan/JD-2J/internal/download"
	"github.com/geekjapan/JD-2J/internal/network"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

func TestListenerPolicy(t *testing.T) {
	for _, args := range [][]string{{"-listen", "192.0.2.1:8443"}, {"-listen", "0.0.0.0:1234"}, {"-tls-cert", "absent"}, {"-tls-key", "absent"}, {"-tls-key", "missing", "-tls-cert", "missing"}} {
		if err := Run(t.Context(), args, strings.NewReader("stop\n"), io.Discard, nil, network.Policy{}); err != errConfig {
			t.Fatal("unexpected listener policy", err)
		}
	}
}

func TestDaemonFixturePolicy(t *testing.T) {
	const only = "http://127.0.0.1:16101"
	for _, args := range [][]string{
		{"-crawler", "not-a-pin"},
		{"-fixture-origin", ""},
		{"-fixture-origin", "https://127.0.0.1:8443"},
		{"-fixture-origin", "http://localhost:9000"},
		{"-fixture-origin", "http://192.168.0.5:8080"},
		{"-fixture-origin", "http://127.0.0.1:0"},
		{"-fixture-origin", only + "/path"},
		{"-fixture-origin", only, "-fixture-origin", only},
		{"-fixture-origin", only, "-listen", "127.0.0.1:40000"},
		{"-fixture-origin", only, "-tls-cert", "x", "-tls-key", "y"},
	} {
		if err := Run(t.Context(), append([]string{"-dir", privateDir(t)}, args...), strings.NewReader("stop\n"), io.Discard, nil, network.Policy{}); err != errConfig {
			t.Fatal("unexpected fixture policy", err)
		}
	}
	s := boundServer(t, local, only)
	token := pair(t, s, "operator").Token
	preparePlan(t, s, token, `{"url":"http://127.0.0.1:16101/file"}`)
	for _, body := range []string{`{"url":"http://127.0.0.1:16102/file"}`, `{"url":"https://files.example.org/file"}`} {
		call(t, s, token, "plan", body, 403)
	}
}

func TestFixtureCannotRunExistingQueue(t *testing.T) {
	dir := privateDir(t)
	db, err := download.Open(dir, download.Options{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Add(download.Spec{URL: "https://files.example.org/file", Name: "queued.bin"})
	if db.Close() != nil || err != nil {
		t.Fatal("prepare queue", err)
	}
	queue := filepath.Join(dir, ".jd2j", "queue.db")
	before, err := os.ReadFile(queue)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-dir", dir, "-fixture-origin", "http://127.0.0.1:16101"}
	if Run(t.Context(), args, strings.NewReader("stop\n"), io.Discard, nil, network.Policy{}) == nil {
		t.Fatal("test daemon started in an existing queue")
	}
	after, err := os.ReadFile(queue)
	stages, globErr := filepath.Glob(filepath.Join(dir, ".jd2j", "*.part*"))
	if err != nil || !bytes.Equal(before, after) || globErr != nil || len(stages) != 0 {
		t.Fatal("test daemon changed the queue")
	}
}

func TestDaemonHandover(t *testing.T) {
	dir := privateDir(t)
	var sent atomic.Int32
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sent.Add(1) }))
	defer fixture.Close()
	var owner *Server
	db, err := download.Open(dir, download.Options{
		FixtureOrigin: fixture.URL, Authority: func(principal string, x download.Intent, current download.Lookup) (api.Grant, error) {
			return owner.authorize(principal, x, current)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	owner, err = New(db, local, fixture.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	admin := pair(t, owner, "admin")
	call(t, owner, admin.Token, "plugins", `{"id":"example-hoster","enabled":true,"origin":"`+fixture.URL+`"}`, 200)
	var job download.Job
	if json.Unmarshal(call(t, owner, admin.Token, "jobs", `{"url":"`+fixture.URL+`/item/demo","name":"test","plugin":"example-hoster"}`, 201), &job) != nil {
		t.Fatal("missing accepted plan")
	}
	if _, err = db.Control(job.ID, "pause"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	first, stop := context.WithCancel(ctx)
	defer stop()
	entered, draining, hold := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	defer release()
	assets := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		close(draining)
		<-hold
	})
	args := []string{"-dir", dir}
	output, console := io.Pipe()
	defer output.Close()
	done := make(chan error, 1)
	go func() {
		done <- Run(first, args, strings.NewReader(""), console, assets, network.Policy{FixtureOrigin: fixture.URL})
		console.Close()
	}()
	line, err := bufio.NewReader(output).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimSpace(line)+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		if res, err := http.DefaultClient.Do(req); err == nil {
			res.Body.Close()
		}
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("request did not start")
	}
	stop()
	select {
	case <-draining:
	case <-ctx.Done():
		t.Fatal("request did not enter shutdown")
	}

	// An incomplete setting must not even be read by the contender while an old handler is live.
	if err := db.SaveConsoleSettings([]byte("{")); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, args, strings.NewReader("stop\n"), io.Discard, nil, network.Policy{FixtureOrigin: fixture.URL}); !errors.Is(err, download.ErrBusy) {
		t.Fatal("competing daemon entered before shutdown", err)
	}
	call(t, owner, admin.Token, "plugins", `{"id":"example-hoster","enabled":false}`, 200)
	release()
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if _, err = db.Control(job.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	next, halt := context.WithCancel(ctx)
	defer halt()
	go func() {
		done <- Run(next, args, strings.NewReader(""), io.Discard, nil, network.Policy{FixtureOrigin: fixture.URL})
	}()
	for {
		current, err := db.Get(job.ID)
		if err != nil || ctx.Err() != nil || sent.Load() != 0 {
			t.Fatal("handover allowed revoked transfer or stalled", err)
		}
		if current.State == "failed" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	halt()
	if err = <-done; err != nil {
		t.Fatal(err)
	}
}

func TestShutdownRefusesNewRequests(t *testing.T) {
	s := testServer(t, local)
	admin := pair(t, s, "admin")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req := request(s.origin, admin.Token, "jobs", `{"url":"https://example.org/file","name":"stale"}`)
	check(t, s, req.WithContext(ctx), http.StatusServiceUnavailable)
	for _, path := range []string{"jobs", "pair"} {
		token, body := admin.Token, `{"url":"https://example.org/file","name":"stale"}`
		if path == "pair" {
			token, body = "", "{}"
		}
		inflight, stop := context.WithCancel(t.Context())
		reader, writer := io.Pipe()
		pending := request(s.origin, token, path, body).WithContext(inflight)
		pending.Body = reader
		go func() {
			_, _ = io.WriteString(writer, body)
			stop()
			writer.Close()
		}()
		check(t, s, pending, http.StatusServiceUnavailable)
		reader.Close()
	}
	if got := call(t, s, admin.Token, "jobs", "", 200); strings.Contains(string(got), "stale") {
		t.Fatal("accepted work after shutdown")
	}
}

func TestDaemonReportsWorkerFailure(t *testing.T) {
	dir := privateDir(t)
	origin := httptest.NewServer(http.NotFoundHandler())
	defer origin.Close()
	queue, err := download.Open(dir, download.Options{FixtureOrigin: origin.URL})
	if err != nil {
		t.Fatal(err)
	}
	_, err = queue.Add(download.Spec{URL: origin.URL, Name: "file"})
	if queue.Close() != nil || err != nil {
		t.Fatal("setup job", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, ".jd2j", "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec("CREATE TRIGGER full BEFORE UPDATE OF state ON jobs WHEN NEW.state='running' BEGIN SELECT RAISE(ABORT,'storage'); END")
	if db.Close() != nil || err != nil {
		t.Fatal("setup failure", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	err = Run(ctx, []string{"-dir", dir}, strings.NewReader(""), io.Discard, nil, network.Policy{FixtureOrigin: origin.URL})
	if !errors.Is(err, download.ErrDisk) {
		t.Fatal("daemon lost worker failure", err)
	}
}

func TestDaemonReportsSettingsFailure(t *testing.T) {
	dir := privateDir(t)
	queue, err := download.Open(dir, download.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := queue.ConsoleSettings(); err != nil {
		t.Fatal(err)
	}
	if err := queue.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, ".jd2j", "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec("CREATE TRIGGER full BEFORE INSERT ON console BEGIN SELECT RAISE(ABORT,'storage'); END")
	if db.Close() != nil || err != nil {
		t.Fatal("setup failure", err)
	}
	input, commands := io.Pipe()
	output, console := io.Pipe()
	defer commands.Close()
	defer output.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, []string{"-dir", dir}, input, console, nil, network.Policy{})
		console.Close()
		input.Close()
	}()
	reader := bufio.NewReader(output)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	origin := strings.TrimSpace(line)
	post := func(path, token, body string, status int) []byte {
		req := request(origin, token, path, body).WithContext(ctx)
		req.URL.Scheme = "http"
		req.URL.Host = req.Host
		req.RequestURI = ""
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status {
			t.Fatal("unexpected response", resp.StatusCode, err)
		}
		return data
	}
	var pair Pair
	if json.Unmarshal(post("pair", "", "{}", 201), &pair) != nil {
		t.Fatal("pairing")
	}
	if _, err := io.WriteString(commands, "grant "+pair.Code+" admin\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := reader.ReadString('\n'); err != nil || line != "ok\n" {
		t.Fatal("grant failed")
	}
	post("settings", pair.Token, `{"parts":1,"priority":2,"notify":true}`, 503)
	if err := <-done; !errors.Is(err, download.ErrDisk) {
		t.Fatal("lost settings error", err)
	}
}

func TestWorkerCancellationBlocksAdmission(t *testing.T) {
	s := testServer(t, local)
	admin := pair(t, s, "admin")
	worker, stop := context.WithCancelCause(t.Context())
	s.stopping = worker.Done()
	stop(download.ErrDisk)
	call(t, s, admin.Token, "jobs", `{"name":"new","url":"https://example.org/file"}`, 503)
	call(t, s, "", "pair", "{}", 503)
	if s.Command("revoke " + admin.Code) {
		t.Fatal("accepted terminal command during shutdown")
	}
}

func TestSecureDaemon(t *testing.T) {
	dir := privateDir(t)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, kind string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	args := []string{"-dir", dir, "-tls-cert", write("server.crt", "CERTIFICATE", cert), "-tls-key", write("server.key", "PRIVATE KEY", raw)}
	input, commands := io.Pipe()
	output, console := io.Pipe()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	defer commands.Close()
	defer output.Close()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, args, input, console, web.Handler(), network.Policy{})
		console.Close()
		input.Close()
	}()
	reader := bufio.NewReader(output)
	line, err := reader.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "https://127.0.0.1:") {
		t.Fatal("TLS daemon not ready")
	}
	location := strings.TrimSpace(line)
	roots := x509.NewCertPool()
	leaf, err := x509.ParseCertificate(cert)
	if err != nil {
		t.Fatal(err)
	}
	roots.AddCert(leaf)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}
	defer client.CloseIdleConnections()
	for _, path := range []string{"/", "/app.js", "/style.css", "/v1/jobs"} {
		res, err := client.Get(location + path)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		want := 200
		if path == "/v1/jobs" {
			want = 401
		}
		if err != nil || len(body) == 0 || res.StatusCode != want || res.TLS == nil || res.TLS.Version != tls.VersionTLS13 {
			t.Fatal("unexpected response", path)
		}
	}
	old := &tls.Config{RootCAs: roots, MaxVersion: tls.VersionTLS12}
	if conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", strings.TrimPrefix(location, "https://"), old); err == nil {
		conn.Close()
		t.Fatal("TLS downgrade")
	}
	if _, err := io.WriteString(commands, "stop\n"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
