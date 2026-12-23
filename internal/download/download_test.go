package download

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"github.com/geekjapan/JD-2J/internal/filename"
	"github.com/geekjapan/JD-2J/internal/network"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

var payload = bytes.Repeat([]byte("0123456789abcdef"), (3<<20)/16+17)

func hash(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func private(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}
func serveRange(w http.ResponseWriter, r *http.Request, data []byte, tag string) {
	w.Header().Set("ETag", tag)
	http.ServeContent(w, r, "file.bin", time.Time{}, bytes.NewReader(data))
}
func openTest(t *testing.T, dir string, srv *httptest.Server, opt Options) *Engine {
	t.Helper()
	opt.FixtureOrigin = srv.URL
	e, err := Open(dir, opt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	return e
}
func add(t *testing.T, e *Engine, s Spec) Job {
	t.Helper()
	j, err := e.Add(s)
	if err != nil {
		t.Fatal(err)
	}
	return j
}
func state(t *testing.T, e *Engine, id, want string) Job {
	t.Helper()
	j, err := e.Get(id)
	if err != nil || j.State != want {
		t.Fatalf("want %s, got %+v (%v)", want, j, err)
	}
	return j
}
func assertFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil || !bytes.Equal(b, data) {
		t.Fatalf("wrong file %s (%d bytes), %v", name, len(b), err)
	}
}
func absent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected output or inaccessible: %v", err)
	}
}

func TestDownload(t *testing.T) {
	for _, tls := range []bool{false, true} {
		t.Run(fmt.Sprint(tls), func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Error("not GET")
				}
				if r.URL.Path == "/first" {
					http.Redirect(w, r, "/next", 302)
					return
				}
				_, _ = w.Write([]byte("ok"))
			})
			start := httptest.NewServer
			if tls {
				start = httptest.NewTLSServer
			}
			srv := start(handler)
			defer srv.Close()
			dir := private(t)
			e := openTest(t, dir, srv, Options{})
			if tls {
				j := add(t, e, Spec{URL: srv.URL + "/first", Name: "untrusted"})
				if e.Run(t.Context(), j.ID) == nil {
					t.Fatal("bad certificate trusted")
				}
				absent(t, filepath.Join(dir, "untrusted"))
				roots := x509.NewCertPool()
				roots.AddCert(srv.Certificate())
				e.client = network.Client(network.Policy{FixtureOrigin: srv.URL, FixtureRoots: roots})
			}
			size := int64(2)
			j := add(t, e, Spec{URL: srv.URL + "/first", Name: "確認.txt", Size: &size, SHA256: hash([]byte("ok"))})
			if err := e.Run(t.Context(), j.ID); err != nil {
				t.Fatal(err)
			}
			assertFile(t, dir, j.Name, []byte("ok"))
			state(t, e, j.ID, "complete")
			if _, err := e.Add(Spec{URL: srv.URL, Name: j.Name}); !errors.Is(err, ErrCollision) {
				t.Fatal(err)
			}
		})
	}
}

func TestInvalidResponses(t *testing.T) {
	for _, mode := range []string{"short", "hash", "size", "error", "encoding", "bad range", "duplicate", "extra", "partial whole"} {
		t.Run(mode, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch mode {
				case "short":
					w.Header().Set("Content-Length", "80")
				case "error":
					w.WriteHeader(403)
				case "encoding":
					w.Header().Set("Content-Encoding", "gzip")
				case "partial whole":
					w.Header().Set("Content-Range", "bytes 0-1/4")
				case "bad range", "duplicate", "extra":
					w.Header().Set("ETag", `"stable"`)
					cr := "bytes 0-1/2"
					if mode == "bad range" {
						cr = "bytes 1-2/3"
					}
					w.Header().Set("Content-Range", cr)
					if mode == "duplicate" {
						w.Header().Add("Content-Range", cr)
					}
					w.WriteHeader(206)
					if mode == "extra" {
						w.(http.Flusher).Flush()
						_, _ = w.Write([]byte("!"))
					}
				}
				_, _ = w.Write([]byte("ab"))
			}))
			defer srv.Close()
			dir := private(t)
			e := openTest(t, dir, srv, Options{})
			spec := Spec{URL: srv.URL + "/path?key=secret", Name: "bad"}
			if mode == "hash" {
				spec.SHA256 = hash([]byte("other"))
			}
			if mode == "size" {
				s := int64(3)
				spec.Size = &s
			}
			j := add(t, e, spec)
			if e.Run(t.Context(), j.ID) == nil {
				t.Fatal("invalid response accepted")
			}
			if strings.Contains(state(t, e, j.ID, "failed").Failure, "secret") {
				t.Fatal("url leaked")
			}
			absent(t, filepath.Join(dir, spec.Name))
		})
	}
}

func TestFileBoundaries(t *testing.T) {
	for _, s := range []string{"", "../escape", "a/b", `a\b`, ".", "..", ".jd2j", "name:stream", "LPT1.xls", "COM²", "NUL.abc", "ends.", " aux", "a\x00b", "x\u202ey", "CON.txt"} {
		if filename.Valid(s) {
			t.Errorf("accepted %q", s)
		}
	}
	dir := private(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer srv.Close()
	s := openTest(t, dir, srv, Options{})
	target := filepath.Join(dir, "existing")
	if err := os.WriteFile(target, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"link", "dangling"} {
		dst := target
		if name == "dangling" {
			dst += ".missing"
		}
		if err := os.Symlink(dst, filepath.Join(dir, name)); err != nil {
			if runtime.GOOS == "windows" {
				t.Log("symbolic links unavailable, checking hard link")
				if err = os.Link(target, filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
			} else {
				t.Fatal(err)
			}
		}
		if err := s.free(name); !errors.Is(err, ErrCollision) {
			t.Fatalf("link allowed: %v", err)
		}
	}
	j := add(t, s, Spec{URL: srv.URL, Name: "output"})
	if err := os.Link(target, filepath.Join(dir, stageName(j.ID))); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(s.Run(t.Context(), j.ID), ErrName) {
		t.Fatal("linked stage opened for writing")
	}
	assertFile(t, dir, "existing", []byte("old"))
}

func TestPublicationRace(t *testing.T) {
	dir := private(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer srv.Close()
	e := openTest(t, dir, srv, Options{})
	j := add(t, e, Spec{URL: srv.URL, Name: "output"})
	e.fault = func(point string) error {
		if point == "before-link" {
			return os.WriteFile(filepath.Join(dir, j.Name), []byte("ok"), 0600)
		}
		return nil
	}
	if !errors.Is(e.Run(t.Context(), j.ID), ErrCollision) {
		t.Fatal("different inode accepted")
	}
	state(t, e, j.ID, "failed")
	if _, err := e.Control(j.ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	absent(t, filepath.Join(dir, stageName(j.ID)))
	assertFile(t, dir, j.Name, []byte("ok"))
}

func TestRestartAtCommitBoundaries(t *testing.T) {
	if point := os.Getenv("JD2J_TEST_CRASH_POINT"); point != "" {
		e, err := Open(os.Getenv("JD2J_TEST_DIR"), Options{FixtureOrigin: os.Getenv("JD2J_TEST_ORIGIN")})
		if err != nil {
			t.Fatal(err)
		}
		e.fault = func(p string) error {
			if p == point {
				os.Exit(75)
			}
			return nil
		}
		if os.Getenv("JD2J_TEST_WORKER") == "daemon" {
			t.Fatalf("crash point not reached: %v", e.Watch(t.Context(), func(context.Context) error { return nil }, nil))
		}
		t.Fatalf("crash point not reached: %v", e.Run(t.Context(), ""))
	}
	for _, worker := range []string{"run", "daemon"} {
		for _, point := range []string{"after-invalidate", "after-reset", "after-write", "after-sync", "after-checkpoint", "before-link", "after-pin", "after-link", "after-complete"} {
			t.Run(worker+"/"+point, func(t *testing.T) {
				var count atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { count.Add(1); serveRange(w, r, payload, `"a"`) }))
				defer srv.Close()
				dir := private(t)
				e := openTest(t, dir, srv, Options{})
				j := add(t, e, Spec{URL: srv.URL, Name: "out", SHA256: hash(payload)})
				if err := os.WriteFile(filepath.Join(dir, stageName(j.ID)), bytes.Repeat([]byte{0xff}, len(payload)+17), 0600); err != nil {
					t.Fatal(err)
				}
				if err := e.Close(); err != nil {
					t.Fatal(err)
				}
				cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRestartAtCommitBoundaries$")
				cmd.Env = append(os.Environ(), "JD2J_TEST_DIR="+dir, "JD2J_TEST_ORIGIN="+srv.URL, "JD2J_TEST_CRASH_POINT="+point, "JD2J_TEST_WORKER="+worker)
				out, err := cmd.CombinedOutput()
				var ex *exec.ExitError
				if !errors.As(err, &ex) || ex.ExitCode() != 75 {
					t.Fatalf("%s: %s %v", point, out, err)
				}
				e = openTest(t, dir, srv, Options{})
				before := count.Load()
				broken := point == "after-write" || point == "after-sync" || point == "after-invalidate" || point == "after-reset"
				if broken && state(t, e, j.ID, "running").Received != 0 {
					t.Fatal("checkpoint ahead of bytes")
				}
				if point == "after-checkpoint" {
					if state(t, e, j.ID, "running").Received != blockSize {
						t.Fatal("missing durable block")
					}
					f, err := os.OpenFile(filepath.Join(dir, stageName(j.ID)), os.O_WRONLY, 0600)
					if err != nil {
						t.Fatal(err)
					}
					_, err = f.Write([]byte("bad"))
					if err != nil {
						t.Fatal(err)
					}
					f.Close()
				}
				for range 2 {
					if err := e.Run(t.Context(), ""); err != nil {
						t.Fatal(err)
					}
				}
				if !broken && point != "after-checkpoint" && count.Load() != before {
					t.Fatal("unnecessary download after crash")
				}
				assertFile(t, dir, j.Name, payload)
				if state(t, e, j.ID, "complete").SHA256 != hash(payload) {
					t.Fatal("wrong hash")
				}
				absent(t, filepath.Join(dir, stageName(j.ID)))
			})
		}
	}
}

func TestStorageFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serveRange(w, r, payload, `"one"`) }))
	defer srv.Close()
	dir := private(t)
	e := openTest(t, dir, srv, Options{})
	j := add(t, e, Spec{URL: srv.URL, Name: "output"})
	e.fault = func(p string) error {
		if p == "after-write" {
			return ErrDisk
		}
		return nil
	}
	if !errors.Is(e.Run(t.Context(), j.ID), ErrDisk) {
		t.Fatal("storage failure not propagated")
	}
	if state(t, e, j.ID, "failed").Received != 0 {
		t.Fatal("checkpoint ahead of storage")
	}
	absent(t, filepath.Join(dir, j.Name))
	e.fault = nil
	if _, err := e.Control(j.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	if err := e.Run(t.Context(), j.ID); err != nil {
		t.Fatal(err)
	}
	assertFile(t, dir, j.Name, payload)
}

func TestResumeResponses(t *testing.T) {
	for _, mode := range []string{"206", "200", "416", "etag", "wrong range", "weak"} {
		t.Run(mode, func(t *testing.T) {
			var ranges, full atomic.Int32
			replacement := bytes.Repeat([]byte{'b'}, len(payload))
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Range") == "" {
					full.Add(1)
					serveRange(w, r, replacement, `"other"`)
					return
				}
				if r.Header.Get("If-Range") == "" {
					tag := `"start"`
					if mode == "weak" {
						tag = `W/"a"`
					}
					serveRange(w, r, payload, tag)
					return
				}
				if r.Header.Get("If-Range") != `"start"` {
					t.Error("wrong validator")
				}
				if r.Header.Get("Range") == "bytes=0-1048575" {
					t.Error("repeated first range")
				}
				ranges.Add(1)
				switch mode {
				case "200":
					w.WriteHeader(200)
				case "416":
					w.WriteHeader(416)
				case "etag":
					w.Header().Set("ETag", `"new"`)
					w.WriteHeader(206)
				case "wrong range":
					w.Header().Set("ETag", `"start"`)
					w.Header().Set("Content-Range", "bytes 0-0/1")
					w.WriteHeader(206)
				default:
					serveRange(w, r, payload, `"start"`)
				}
			}))
			defer srv.Close()
			dir := private(t)
			e := openTest(t, dir, srv, Options{})
			j := add(t, e, Spec{URL: srv.URL, Name: "out", Parts: 3})
			err := e.Run(t.Context(), j.ID)
			if mode == "wrong range" {
				if !errors.Is(err, ErrProtocol) {
					t.Fatal(err)
				}
				absent(t, filepath.Join(dir, j.Name))
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if mode == "206" {
				assertFile(t, dir, j.Name, payload)
				if ranges.Load() != 3 || full.Load() != 0 {
					t.Fatal("unexpected range plan")
				}
			} else {
				assertFile(t, dir, j.Name, replacement)
				if full.Load() != 1 {
					t.Fatal("wrong generation")
				}
			}
		})
	}
}

func TestConfirmedOrigin(t *testing.T) {
	opt := Options{Connections: 2}
	for _, tc := range []struct {
		from, to string
		allow    bool
	}{
		{"https://download.example.org", "https://download.example.org:443", true},
		{"https://download.example.org:443", "https://DOWNLOAD.example.org", true},
		{"http://download.example.org:80", "http://download.example.org", true},
		{"http://download.example.org", "http://download.example.org:80", true},
		{"https://download.example.org:8443", "https://download.example.org:8443", true},
		{"https://download.example.org", "https://cdn.example.org", false},
		{"https://download.example.org", "https://download.example.org:8443", false},
		{"https://download.example.org:8443", "https://download.example.org", false},
		{"http://download.example.org:443", "https://download.example.org", false},
		{"https://download.example.org", "http://download.example.org", false},
	} {
		first := httptest.NewRequest("GET", tc.from+"/a", nil)
		next := httptest.NewRequest("GET", tc.to+"/b", nil)
		client := opt.directClient(first.URL)
		err := client.CheckRedirect(next, []*http.Request{first})
		if (err == nil) != tc.allow {
			t.Errorf("redirect %q -> %q: %v", tc.from, tc.to, err)
		}
	}
}

func TestConfirmedRestart(t *testing.T) {
	checkControls(t, true)
}

func TestControlsAndLock(t *testing.T) {
	checkControls(t, false)
}

func checkControls(t *testing.T, confirmed bool) {
	t.Helper()
	gate := make(chan struct{})
	var once sync.Once
	var resumed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-Range") != "" && !resumed.Load() {
			once.Do(func() { close(gate) })
			<-r.Context().Done()
			return
		}
		serveRange(w, r, payload, `"one"`)
	}))
	defer srv.Close()
	dir := private(t)
	e := openTest(t, dir, srv, Options{})
	ctrl := openTest(t, dir, srv, Options{})
	enqueue := e.Add
	if confirmed {
		enqueue = func(spec Spec) (Job, error) { return e.AddConfirmed(spec, time.Now().Add(time.Minute).UnixMilli()) }
	}
	j, err := enqueue(Spec{URL: srv.URL, Name: "out", Parts: 2, SHA256: hash(payload)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- e.Run(ctx, j.ID) }()
	select {
	case <-gate:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if !errors.Is(ctrl.Run(ctx, j.ID), ErrBusy) {
		t.Fatal("duplicate worker")
	}
	if _, err := ctrl.Control(j.ID, "pause"); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if state(t, ctrl, j.ID, "paused").Received != blockSize {
		t.Fatal("wrong pause")
	}
	absent(t, filepath.Join(dir, j.Name))
	if confirmed {
		if err := errors.Join(ctrl.Close(), e.Close()); err != nil {
			t.Fatal(err)
		}
		ctrl = openTest(t, dir, srv, Options{})
		e = ctrl
	}
	resumed.Store(true)
	if _, err := ctrl.Control(j.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Run(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	assertFile(t, dir, j.Name, payload)
	k := add(t, e, Spec{URL: srv.URL, Name: "cancelled"})
	if _, err := ctrl.Control(k.ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Run(ctx, ""); err != nil {
		t.Fatal(err)
	}
	state(t, ctrl, k.ID, "cancelled")
	absent(t, filepath.Join(dir, k.Name))
}

func TestQueuePriorityAndRetry(t *testing.T) {
	var mu sync.Mutex
	var order []string
	var tries atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		order = append(order, r.URL.Path)
		mu.Unlock()
		if r.URL.Path == "/high" {
			switch tries.Add(1) {
			case 1:
				w.WriteHeader(429)
				return
			case 2:
				w.WriteHeader(503)
				return
			case 3:
				w.Header().Set("Content-Length", "16")
				_, _ = io.WriteString(w, "short")
				return
			}
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()
	dir := private(t)
	e := openTest(t, dir, srv, Options{Jobs: 1, Retries: 3})
	add(t, e, Spec{URL: srv.URL + "/low", Name: "low", Priority: -1})
	high := add(t, e, Spec{URL: srv.URL + "/high", Name: "high", Priority: 1})
	if err := e.Run(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if state(t, e, high.ID, "complete").Retries != 3 {
		t.Fatal("wrong retry count")
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(order, ",") != "/high,/high,/high,/high,/low" {
		t.Fatal(order)
	}
}

func TestParallelLimitAndRate(t *testing.T) {
	var active, peak atomic.Int32
	ready := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := active.Add(1)
		defer active.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		if n == 2 {
			once.Do(func() { close(ready) })
		}
		select {
		case <-ready:
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write(bytes.Repeat([]byte("x"), 4096))
	}))
	defer srv.Close()
	e := openTest(t, private(t), srv, Options{Jobs: 4, Connections: 2, BytesPerSecond: 65536})
	for i := range 4 {
		add(t, e, Spec{URL: srv.URL, Name: "data" + strconv.Itoa(i)})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	start := time.Now()
	if err := e.Run(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if peak.Load() != 2 || time.Since(start) < 230*time.Millisecond {
		t.Fatal("incorrect concurrency or aggregate rate")
	}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// served answers in memory, so that a test can run on a synthetic clock. read observes the bytes that the engine takes.
func served(e *Engine, read func(n int), handler http.HandlerFunc) {
	e.client = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		handler(w, r)
		resp := w.Result()
		resp.Request = r
		resp.Body = watchedBody{resp.Body, read}
		return resp, nil
	})}
}

type slowDisk struct {
	*os.File
	write func(off int64)
	sync  time.Duration
}

func (f slowDisk) WriteAt(b []byte, off int64) (int, error) {
	if f.write != nil {
		f.write(off)
	}
	return f.File.WriteAt(b, off)
}

func (f slowDisk) Sync() error {
	time.Sleep(f.sync)
	return f.File.Sync()
}

type watchedBody struct {
	io.Reader
	read func(n int)
}

func (b watchedBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.read(n)
	return n, err
}

func (watchedBody) Close() error { return nil }

// Time spent on slow reads and durable writes counts toward the limit instead of adding to it.
func TestRateCreditsSlowWork(t *testing.T) {
	const rate = 16 << 20
	data := make([]byte, 16*blockSize)
	for _, test := range []struct {
		name  string
		jobs  int
		stall time.Duration
		sync  time.Duration
	}{
		{"slow reads", 1, 250 * time.Microsecond, 0},
		{"durable writes", 1, 0, 35 * time.Millisecond},
		{"parallel", 4, 250 * time.Microsecond, 35 * time.Millisecond},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := private(t)
			synctest.Test(t, func(t *testing.T) {
				e := openTest(t, dir, &httptest.Server{}, Options{Jobs: test.jobs, BytesPerSecond: rate})
				served(e, func(int) { time.Sleep(test.stall) }, func(w http.ResponseWriter, r *http.Request) { serveRange(w, r, data, `"a"`) })
				e.wrapStage = func(f *os.File) stage { return slowDisk{File: f, sync: test.sync} }
				for i := range test.jobs {
					add(t, e, Spec{URL: "https://example.invalid/", Name: "file" + strconv.Itoa(i)})
				}
				start := time.Now()
				if err := e.Run(t.Context(), ""); err != nil {
					t.Fatal(err)
				}
				used := float64(test.jobs*len(data)) / time.Since(start).Seconds() / rate
				if used < 0.9 || used > 1.0001 {
					t.Fatalf("used %.2f of the limit", used)
				}
			})
		})
	}
}

// Every flush takes 10 ms here, and a commit takes five. Only a few of them may hold up the network.
func TestSlowFlushesFitTheLimit(t *testing.T) {
	const flush = 10 * time.Millisecond
	data := make([]byte, 32*blockSize)
	for _, test := range []struct{ jobs, files, rate int }{{1, 1, 16 << 20}, {4, 4, 16 << 20}, {2, 4, 32 << 20}} {
		t.Run(fmt.Sprint(test.jobs, test.files), func(t *testing.T) {
			dir := private(t)
			synctest.Test(t, func(t *testing.T) {
				e := openTest(t, dir, &httptest.Server{}, Options{Jobs: test.jobs, BytesPerSecond: int64(test.rate)})
				served(e, func(int) {}, func(w http.ResponseWriter, r *http.Request) { serveRange(w, r, data, `"a"`) })
				e.wrapStage = func(f *os.File) stage { return slowDisk{File: f, sync: flush} }
				e.fault = func(phase string) error {
					if phase == "before-commit" {
						time.Sleep(5 * flush)
					}
					return nil
				}
				for i := range test.files {
					add(t, e, Spec{URL: "https://example.invalid/", Name: "file" + strconv.Itoa(i)})
				}
				start := time.Now()
				if err := e.Run(t.Context(), ""); err != nil {
					t.Fatal(err)
				}
				used := float64(test.files*len(data)) / time.Since(start).Seconds() / float64(test.rate)
				if used < 0.9 || used > 1.0001 {
					t.Fatalf("used %.3f of the limit", used)
				}
			})
		})
	}
}

// A disk that stops for most of a second in the middle of a file must not stop the network.
func TestStalledFlushKeepsReading(t *testing.T) {
	const rate = 16 << 20
	data := make([]byte, 32*blockSize)
	dir := private(t)
	synctest.Test(t, func(t *testing.T) {
		e := openTest(t, dir, &httptest.Server{}, Options{BytesPerSecond: rate})
		served(e, func(int) {}, func(w http.ResponseWriter, r *http.Request) { serveRange(w, r, data, `"a"`) })
		var syncs atomic.Int32
		e.fault = func(phase string) error {
			if phase == "after-sync" && syncs.Add(1) == 8 {
				time.Sleep(900 * time.Millisecond)
			}
			return nil
		}
		add(t, e, Spec{URL: "https://example.invalid/", Name: "file"})
		start := time.Now()
		if err := e.Run(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		if used := float64(len(data)) / time.Since(start).Seconds() / rate; syncs.Load() < 8 || used < 0.9 || used > 1.0001 {
			t.Fatalf("used %.3f of the limit", used)
		}
	})
}

// Records wait up to commitEvery to share a commit. A transfer that waits for them has no use for company.
func TestFullQueueCommitsAtOnce(t *testing.T) {
	data := make([]byte, 80*blockSize)
	dir := private(t)
	synctest.Test(t, func(t *testing.T) {
		e := openTest(t, dir, &httptest.Server{}, Options{})
		served(e, func(int) {}, func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(time.Millisecond) // Each block gets a flush of its own.
			serveRange(w, r, data, `"a"`)
		})
		add(t, e, Spec{URL: "https://example.invalid/", Name: "file"})
		start := time.Now()
		if err := e.Run(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took > commitEvery/2 {
			t.Fatalf("took %s, because blocks waited for a commit that waited for company", took)
		}
	})
}

// A change that another commit included must not wait for a commit of its own.
func TestCommittedChangeReturnsAtOnce(t *testing.T) {
	dir := private(t)
	synctest.Test(t, func(t *testing.T) {
		e := openTest(t, dir, &httptest.Server{}, Options{})
		e.fault = func(string) error { time.Sleep(40 * time.Millisecond); return nil }
		for i := range 20 {
			insert := "INSERT INTO withheld(slot,item) VALUES(?,?)"
			first := e.enlist(t.Context(), insert, "slot", 2*i)
			if err := e.write(t.Context(), urgent, insert, "slot", 2*i+1); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			if err := e.settle(first, nil); err != nil || time.Since(start) > 0 {
				t.Fatalf("waited %s: %v", time.Since(start), err)
			}
		}
	})
}

// A commit holds the only connection to the database. The one that claims a job must not start before the jobs that
// begin with it have read what they need for their first request.
func TestJobsThatStartTogetherAskAtOnce(t *testing.T) {
	const jobs, commit = 4, 50 * time.Millisecond
	dir := private(t)
	synctest.Test(t, func(t *testing.T) {
		e := openTest(t, dir, &httptest.Server{}, Options{Jobs: jobs})
		start := time.Now()
		var late atomic.Int32
		served(e, func(int) {}, func(w http.ResponseWriter, r *http.Request) {
			if time.Since(start) > 0 {
				late.Add(1)
			}
			serveRange(w, r, []byte("data"), `"a"`)
		})
		e.fault = func(phase string) error {
			if phase == "before-commit" {
				time.Sleep(commit)
			}
			return nil
		}
		for i := range jobs {
			add(t, e, Spec{URL: "https://example.invalid/", Name: "file" + strconv.Itoa(i)})
		}
		start = time.Now()
		if err := e.Run(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		if n := late.Load(); n > 0 {
			t.Fatalf("%d of %d first requests waited for a commit", n, jobs)
		}
	})
}

// The end of a job needs one flush and two commits. A commit of block records that starts shortly before must not add
// a third, whatever the time since the last one.
func TestEndWaitsForTwoCommits(t *testing.T) {
	const flush, commit = 10 * time.Millisecond, 50 * time.Millisecond
	for blocks := 9; blocks <= 12; blocks++ {
		t.Run(strconv.Itoa(blocks), func(t *testing.T) {
			data := make([]byte, int64(blocks)*blockSize)
			dir := private(t)
			synctest.Test(t, func(t *testing.T) {
				e := openTest(t, dir, &httptest.Server{}, Options{BytesPerSecond: 16 << 20})
				var last time.Time
				served(e, func(int) { last = time.Now() }, func(w http.ResponseWriter, r *http.Request) { serveRange(w, r, data, `"a"`) })
				e.wrapStage = func(f *os.File) stage { return slowDisk{File: f, sync: flush} }
				e.fault = func(phase string) error {
					if phase == "before-commit" {
						time.Sleep(commit)
					}
					return nil
				}
				add(t, e, Spec{URL: "https://example.invalid/", Name: "file"})
				if err := e.Run(t.Context(), ""); err != nil {
					t.Fatal(err)
				}
				// The limiter delays the last bytes after their read.
				if took := time.Since(last); took > flush+2*commit+3*time.Millisecond {
					t.Fatalf("ended %s after the last byte", took)
				}
			})
		})
	}
}

// No other job can share the commits of a lone one, so waiting for company would only delay it.
func TestLoneChangeCommitsAtOnce(t *testing.T) {
	const commit = 80 * time.Millisecond
	dir := private(t)
	synctest.Test(t, func(t *testing.T) {
		e := openTest(t, dir, &httptest.Server{}, Options{})
		e.fault = func(string) error { time.Sleep(commit); return nil }
		for i := range 3 {
			start := time.Now()
			err := e.write(t.Context(), urgent, "INSERT INTO withheld(slot,item) VALUES(?,?)", "slot", i)
			if took := time.Since(start); err != nil || took > commit {
				t.Fatalf("change %d took %s: %v", i, took, err)
			}
		}
	})
}

// The last flush and the verification both only wait for the disk or the processor, so neither waits for the other.
// The job ends after both, and a flush that fails in the meantime still fails the job.
func TestVerificationOverlapsLastFlush(t *testing.T) {
	data := make([]byte, 2*blockSize)
	for _, broken := range []bool{false, true} {
		t.Run(fmt.Sprint(broken), func(t *testing.T) {
			dir := private(t)
			synctest.Test(t, func(t *testing.T) {
				e := openTest(t, dir, &httptest.Server{}, Options{})
				served(e, func(int) {}, func(w http.ResponseWriter, r *http.Request) { serveRange(w, r, data, `"a"`) })
				j := add(t, e, Spec{URL: "https://example.invalid/", Name: "file"})
				checked := make(chan struct{})
				e.fault = func(phase string) error {
					if phase == "before-check" {
						close(checked)
					}
					return nil
				}
				var syncs atomic.Int32
				e.wrapStage = func(f *os.File) stage {
					return lateSync{f, func() error {
						if syncs.Add(1) == 1 {
							return nil
						}
						select {
						case <-checked:
						case <-time.After(time.Minute):
							t.Error("the verification waited for the flush")
						}
						time.Sleep(time.Second)
						if now, err := e.Get(j.ID); err != nil || now.State != "running" || now.Received != blockSize {
							t.Error("recorded before the flush", now, err)
						}
						if broken {
							return errors.New("broken")
						}
						return nil
					}}
				}
				err := e.Run(t.Context(), "")
				if broken {
					if !errors.Is(err, ErrDisk) {
						t.Fatal("lost failure", err)
					}
					absent(t, filepath.Join(dir, j.Name))
				} else if err != nil {
					t.Fatal(err)
				} else {
					state(t, e, j.ID, "complete")
				}
			})
		})
	}
}

type lateSync struct {
	*os.File
	sync func() error
}

func (f lateSync) Sync() error { return f.sync() }

// The blocks held for a slow disk depend on the connections, not on the number of jobs.
func TestSlowDiskBoundsBlocks(t *testing.T) {
	const jobs, connections, size = 12, 4, 8 * blockSize
	data := make([]byte, size)
	dir := private(t)
	synctest.Test(t, func(t *testing.T) {
		e := openTest(t, dir, &httptest.Server{}, Options{Jobs: jobs, Connections: connections})
		var read, written atomic.Int64
		served(e, func(n int) { read.Add(int64(n)) }, func(w http.ResponseWriter, r *http.Request) { serveRange(w, r, data, `"a"`) })
		release := make(chan struct{})
		e.wrapStage = func(f *os.File) stage {
			return slowDisk{File: f, write: func(off int64) {
				if off > 0 {
					<-release
				}
				written.Add(blockSize)
			}}
		}
		for i := range jobs {
			add(t, e, Spec{URL: "https://example.invalid/", Name: "file" + strconv.Itoa(i), Parts: 2})
		}
		done := make(chan error, 1)
		go func() { done <- e.Run(t.Context(), "") }()
		time.Sleep(time.Minute)
		if held := (read.Load() - written.Load()) / blockSize; held < connections || held > connections+2 {
			t.Errorf("held %d blocks for %d connections", held, connections)
		}
		close(release)
		if err := <-done; err != nil || written.Load() != jobs*size {
			t.Fatal(err, written.Load())
		}
	})
}

func TestDiskFailureStopsStalledOrigin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(make([]byte, blockSize+10))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	e := openTest(t, private(t), srv, Options{})
	e.wrapStage = func(f *os.File) stage { return &fullDisk{File: f, mode: "full"} }
	add(t, e, Spec{URL: srv.URL, Name: "output"})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := e.Run(ctx, ""); !errors.Is(err, ErrDisk) || ctx.Err() != nil {
		t.Fatal(err, ctx.Err())
	}
}

// A new job must not wait for the poll that finds the jobs of other processes.
func TestAddedJobStartsAtOnce(t *testing.T) {
	dir := private(t)
	synctest.Test(t, func(t *testing.T) {
		e := openTest(t, dir, &httptest.Server{}, Options{})
		first := make(chan time.Time, 1)
		served(e, func(int) {}, func(w http.ResponseWriter, r *http.Request) {
			first <- time.Now()
			serveRange(w, r, []byte("data"), `"a"`)
		})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- e.Watch(ctx, func(context.Context) error { return nil }, nil) }()
		time.Sleep(250 * time.Millisecond)
		start := time.Now()
		j := add(t, e, Spec{URL: "https://example.invalid/", Name: "file"})
		if waited := (<-first).Sub(start); waited > 10*time.Millisecond {
			t.Errorf("first request after %s", waited)
		}
		time.Sleep(time.Second)
		state(t, e, j.ID, "complete")
		cancel()
		<-done
	})
}

// A finished download waits for the disk alone, so it must not keep the next one from the network.
func TestNextJobReadsDuringPublication(t *testing.T) {
	dir := private(t)
	synctest.Test(t, func(t *testing.T) {
		e := openTest(t, dir, &httptest.Server{}, Options{Jobs: 1})
		second := make(chan struct{})
		served(e, func(int) {}, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/file1" {
				close(second)
			}
			serveRange(w, r, []byte("data"), `"a"`)
		})
		var once sync.Once
		e.fault = func(phase string) error {
			if phase == "before-link" {
				once.Do(func() {
					select {
					case <-second:
					case <-time.After(time.Minute):
						t.Error("the next job waited for the publication")
					}
				})
			}
			return nil
		}
		for i := range 2 {
			name := "file" + strconv.Itoa(i)
			add(t, e, Spec{URL: "https://example.invalid/" + name, Name: name, Priority: 1 - i})
		}
		if err := e.Run(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
	})
}

// The first job needs only the disk once it has read everything. The next one may then ask for its first block, but it
// neither counts as running nor touches a file before the first job stops running, and a control can still remove it.
func TestNextJobReadsDuringVerification(t *testing.T) {
	for _, action := range []string{"", "pause", "cancel", "retry"} {
		t.Run(action, func(t *testing.T) {
			dir := private(t)
			synctest.Test(t, func(t *testing.T) {
				e := openTest(t, dir, &httptest.Server{}, Options{Jobs: 1, Retries: 1})
				var jobs [2]Job
				second := make(chan struct{})
				var asked atomic.Int32
				served(e, func(int) {}, func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/file1" && asked.Add(1) == 1 {
						close(second)
						if action == "retry" {
							w.WriteHeader(http.StatusServiceUnavailable)
							return
						}
					}
					serveRange(w, r, []byte("data"), `"a"`)
				})
				var once sync.Once
				e.fault = func(phase string) error {
					if phase == "before-check" {
						once.Do(func() {
							select {
							case <-second:
							case <-time.After(time.Minute):
								t.Error("the next job waited for the verification")
								return
							}
							time.Sleep(time.Second)
							waiting, err := e.Get(jobs[1].ID)
							_, stage := os.Lstat(filepath.Join(dir, stageName(jobs[1].ID)))
							if err != nil || waiting.State != "queued" || !errors.Is(stage, os.ErrNotExist) {
								t.Error("the next job began before the first one ended", waiting, err, stage)
							}
							if action == "pause" || action == "cancel" {
								if _, err := e.Control(jobs[1].ID, action); err != nil {
									t.Error(err)
								}
							}
						})
					}
					return nil
				}
				for i := range jobs {
					name := "file" + strconv.Itoa(i)
					jobs[i] = add(t, e, Spec{URL: "https://example.invalid/" + name, Name: name, Priority: 1 - i})
				}
				if err := e.Run(t.Context(), ""); err != nil {
					t.Fatal(err)
				}
				state(t, e, jobs[0].ID, "complete")
				state(t, e, jobs[1].ID, map[string]string{"": "complete", "retry": "complete", "pause": "paused", "cancel": "cancelled"}[action])
				absent(t, filepath.Join(dir, stageName(jobs[1].ID)))
			})
		})
	}
}

// A storage failure counts even if the shutdown that it meets was reported first.
func TestStorageFailureAfterShutdown(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	first, second := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(make([]byte, blockSize))
		w.(http.Flusher).Flush()
		<-first
		_, _ = w.Write(make([]byte, blockSize))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	e := openTest(t, private(t), srv, Options{})
	add(t, e, Spec{URL: srv.URL, Name: "output"})
	var syncs atomic.Int32
	e.fault = func(phase string) error {
		switch phase {
		case "after-sync":
			if syncs.Add(1) == 1 {
				close(first)
				return nil
			}
			close(second)
			<-ctx.Done()
		case "after-checkpoint":
			select {
			case <-second:
			case <-ctx.Done():
			}
			cancel()
			time.Sleep(100 * time.Millisecond)
			return ErrDisk
		}
		return nil
	}
	if err := e.Run(ctx, ""); syncs.Load() != 2 || !errors.Is(err, ErrDisk) {
		t.Fatal(syncs.Load(), err)
	}
}

func TestRateAfterIdle(t *testing.T) {
	const rate = 16 << 20
	synctest.Test(t, func(t *testing.T) {
		var l limiter
		l.rate = rate
		read := func(n int) time.Duration {
			start := time.Now()
			for range n {
				if err := l.wait(t.Context(), 32<<10); err != nil {
					t.Fatal(err)
				}
			}
			return time.Since(start).Round(time.Millisecond)
		}
		l.start()
		if took := read(512); took != time.Second {
			t.Fatalf("first second took %s", took)
		}
		time.Sleep(time.Minute)
		l.start()
		if took := read(512); took != time.Second {
			t.Fatalf("idle time became a burst: %s", took)
		}
		time.Sleep(500 * time.Millisecond)
		if took := read(512); took != time.Second-rateCredit {
			t.Fatalf("a stall was made up by %s", time.Second-took)
		}
	})
}

func TestSharedCheckpoints(t *testing.T) {
	e := openTest(t, private(t), &httptest.Server{}, Options{})
	var jobs []string
	for i := range 3 {
		jobs = append(jobs, add(t, e, Spec{URL: "https://example.invalid/", Name: "file" + strconv.Itoa(i)}).ID)
	}
	record := func() []error {
		var group sync.WaitGroup
		failures := make([]error, 24)
		for i := range failures {
			group.Go(func() {
				start := int64(i/len(jobs)) * blockSize
				failures[i] = e.write(t.Context(), nil, "INSERT INTO blocks(id,start,end,digest) VALUES(?,?,?,?)", jobs[i%len(jobs)], start, start+blockSize, "sum")
			})
		}
		group.Wait()
		return failures
	}
	if err := errors.Join(record()...); err != nil {
		t.Fatal(err)
	}
	for _, id := range jobs {
		if j, err := e.Get(id); err != nil || j.Received != 8*blockSize {
			t.Fatal(j, err)
		}
	}
	for _, err := range record() {
		if !errors.Is(err, ErrDisk) {
			t.Fatal("a failed commit was reported as durable", err)
		}
	}
}

func TestShutdownPausesWholeTransfer(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(make([]byte, 2*blockSize))
		w.(http.Flusher).Flush()
		cancel(ErrDisk)
		<-r.Context().Done()
	}))
	defer srv.Close()
	e := openTest(t, private(t), srv, Options{})
	j := add(t, e, Spec{URL: srv.URL, Name: "output"})
	_ = e.Run(ctx, "")
	if j = state(t, e, j.ID, "paused"); j.Failure != "" {
		t.Fatal(j.Failure)
	}
}
