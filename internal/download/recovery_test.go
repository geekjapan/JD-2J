package download

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type fullDisk struct {
	*os.File
	mode    string
	written bool
}

func (f *fullDisk) WriteAt(p []byte, off int64) (int, error) {
	f.written = true
	switch f.mode {
	case "short":
		return f.File.WriteAt(p[:len(p)-1], off)
	case "full":
		return 0, syscall.ENOSPC
	}
	return f.File.WriteAt(p, off)
}

func (f *fullDisk) Sync() error {
	if f.written && f.mode == "sync" {
		return syscall.ENOSPC
	}
	return f.File.Sync()
}

func (f *fullDisk) ReadAt(p []byte, off int64) (int, error) {
	if f.mode == "read" {
		return 0, syscall.EIO
	}
	return f.File.ReadAt(p, off)
}

func (f *fullDisk) Stat() (os.FileInfo, error) {
	if f.mode == "stat" {
		return nil, syscall.EIO
	}
	return f.File.Stat()
}

func TestReadFailureKeepsCheckpoint(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		serveRange(w, r, payload, `"one"`)
	}))
	defer srv.Close()
	dir := private(t)
	e := openTest(t, dir, srv, Options{})
	j := add(t, e, Spec{URL: srv.URL, Name: "test"})
	e.fault = func(phase string) error {
		if phase == "after-checkpoint" {
			return ErrDisk
		}
		return nil
	}
	if !errors.Is(e.Run(t.Context(), j.ID), ErrDisk) {
		t.Fatal("missing initial checkpoint")
	}
	saved := state(t, e, j.ID, "failed").Received
	if saved == 0 {
		t.Fatal("empty checkpoint")
	}
	e.fault = nil
	before := calls.Load()
	for _, mode := range []string{"read", "stat"} {
		e.wrapStage = func(f *os.File) stage { return &fullDisk{File: f, mode: mode} }
		if _, err := e.Control(j.ID, "resume"); err != nil {
			t.Fatal(err)
		}
		if err := e.Run(t.Context(), j.ID); !errors.Is(err, ErrDisk) {
			t.Fatal(mode, err)
		}
		if state(t, e, j.ID, "failed").Received != saved || calls.Load() != before {
			t.Fatal("checkpoint overwritten or new network request")
		}
	}
	e.wrapStage = nil
	if _, err := e.Control(j.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	if err := e.Run(t.Context(), j.ID); err != nil {
		t.Fatal(err)
	}
	assertFile(t, dir, j.Name, payload)
}

func TestStageErrors(t *testing.T) {
	for _, x := range []struct{ err, want error }{
		{os.ErrNotExist, ErrIntegrity}, {pathError(os.ErrNotExist), ErrIntegrity},
		{ErrName, ErrName}, {os.ErrPermission, ErrDisk}, {syscall.EIO, ErrDisk}, {pathError(syscall.EIO), ErrDisk},
	} {
		if got := stageError(x.err); got != x.want {
			t.Errorf("stageError(%v) = %v, want %v", x.err, got, x.want)
		}
	}
}

func TestMissingStageRecovery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	defer srv.Close()
	dir := private(t)
	e := openTest(t, dir, srv, Options{Jobs: 1})
	j := add(t, e, Spec{URL: srv.URL, Name: "lost"})
	e.fault = func(phase string) error {
		if phase == "before-link" {
			return ErrDisk
		}
		return nil
	}
	if !errors.Is(e.Run(t.Context(), j.ID), ErrDisk) {
		t.Fatal("missing storage error")
	}
	state(t, e, j.ID, "publishing")
	if err := e.root.Remove(stageName(j.ID)); err != nil {
		t.Fatal(err)
	}
	e.fault = nil
	watchNext(t, e, dir, srv)
	state(t, e, j.ID, "failed")
}

func watchNext(t *testing.T, e *Engine, dir string, srv *httptest.Server) {
	t.Helper()
	other := add(t, e, Spec{URL: srv.URL, Name: "next"})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- e.Watch(ctx, func(context.Context) error { return nil }, nil) }()
	for {
		select {
		case err := <-done:
			t.Fatal("a missing stage blocked unrelated work", err)
		case <-time.After(10 * time.Millisecond):
		}
		job, err := e.Get(other.ID)
		if err != nil {
			t.Fatal(err)
		}
		if job.State == "complete" {
			break
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	assertFile(t, dir, other.Name, []byte("ok"))
}

func TestMissingPin(t *testing.T) {
	dir := private(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	defer srv.Close()
	e := openTest(t, dir, srv, Options{Jobs: 1})
	j := add(t, e, Spec{URL: srv.URL, Name: "lost", Priority: 10})
	var hit, protected bool
	e.fault = func(phase string) error {
		if phase != "after-pin" || hit {
			return nil
		}
		hit = true
		err := e.root.Remove(stageName(j.ID) + ".verified")
		if runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(32)) {
			protected = true
			return nil
		}
		return err
	}
	watchNext(t, e, dir, srv)
	if !hit {
		t.Fatal("missing verification point")
	}
	if protected {
		assertFile(t, dir, j.Name, []byte("ok"))
		return
	}
	if state(t, e, j.ID, "failed").Failure != ErrIntegrity.Error() {
		t.Fatal("missing pin was not recorded as a verification failure")
	}
	absent(t, filepath.Join(dir, j.Name))
	e.fault = nil
	if _, err := e.Control(j.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	if err := e.Run(t.Context(), j.ID); err != nil {
		t.Fatal(err)
	}
	assertFile(t, dir, j.Name, []byte("ok"))
}

func TestLateStorageFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok")
	}))
	defer srv.Close()
	e := openTest(t, private(t), srv, Options{})
	j := add(t, e, Spec{URL: srv.URL, Name: "item"})
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	stopping := make(chan struct{})
	e.fault = func(phase string) error {
		if phase == "before-link" {
			stop()
			<-stopping
			return ErrDisk
		}
		return nil
	}
	if err := e.Watch(ctx, func(context.Context) error { return nil }, func() { close(stopping) }); !errors.Is(err, ErrDisk) {
		t.Fatal("lost finalization failure", err)
	}
	state(t, e, j.ID, "publishing")
}

func TestCheckpointFailures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serveRange(w, r, payload, `"a"`) }))
	defer srv.Close()
	for _, mode := range []string{"full", "short", "sync", "sql"} {
		t.Run(mode, func(t *testing.T) {
			dir := private(t)
			e := openTest(t, dir, srv, Options{})
			e.wrapStage = func(f *os.File) stage { return &fullDisk{File: f, mode: mode} }
			if mode == "sql" {
				if _, err := e.db.Exec("CREATE TRIGGER fail BEFORE INSERT ON blocks BEGIN SELECT RAISE(ABORT,'disk full'); END"); err != nil {
					t.Fatal(err)
				}
			}
			j := add(t, e, Spec{URL: srv.URL, Name: "file"})
			if err := e.Run(t.Context(), j.ID); !errors.Is(err, ErrDisk) {
				t.Fatal(err)
			}
			if state(t, e, j.ID, "failed").Received != 0 {
				t.Fatal("bad checkpoint")
			}
			absent(t, filepath.Join(dir, j.Name))
			e.wrapStage = nil
			if _, err := e.db.Exec("DROP TRIGGER IF EXISTS fail"); err != nil {
				t.Fatal(err)
			}
			if _, err := e.Control(j.ID, "resume"); err != nil {
				t.Fatal(err)
			}
			if err := e.Run(t.Context(), j.ID); err != nil {
				t.Fatal(err)
			}
			assertFile(t, dir, j.Name, payload)
		})
	}
}

func TestStageSwap(t *testing.T) {
	dir := private(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	defer srv.Close()
	e := openTest(t, dir, srv, Options{})
	j := add(t, e, Spec{URL: srv.URL, Name: "safe"})
	var protected bool
	e.fault = func(p string) error {
		if p != "before-pin" {
			return nil
		}
		path := filepath.Join(dir, stageName(j.ID))
		if err := os.Rename(path, path+".moved"); err != nil {
			if runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(32)) {
				protected = true
				return nil
			}
			return err
		}
		return os.WriteFile(path, []byte("xx"), 0600)
	}
	err := e.Run(t.Context(), j.ID)
	if protected {
		if err != nil {
			t.Fatal(err)
		}
		assertFile(t, dir, j.Name, []byte("ok"))
	} else {
		if !errors.Is(err, ErrName) {
			t.Fatal(err)
		}
		absent(t, filepath.Join(dir, j.Name))
	}
	absent(t, filepath.Join(dir, stageName(j.ID)+".verified"))
}

func TestControlDuringVerification(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serveRange(w, r, payload, `"same"`) }))
	defer srv.Close()
	dir := private(t)
	e := openTest(t, dir, srv, Options{})
	j := add(t, e, Spec{URL: srv.URL, Name: "file"})
	ready := make(chan struct{})
	unblock := make(chan struct{})
	var once sync.Once
	e.fault = func(p string) error {
		if p == "before-check" {
			once.Do(func() { close(ready); <-unblock })
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx, j.ID) }()
	select {
	case <-ready:
	case <-ctx.Done():
		close(unblock)
		t.Fatal(ctx.Err())
	}
	changed := make(chan error, 1)
	go func() { _, err := e.Control(j.ID, "pause"); changed <- err }()
	select {
	case err := <-changed:
		close(unblock)
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		close(unblock)
		t.Fatal("checkpoint validation held the DB lock")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	state(t, e, j.ID, "paused")
}

func TestCancelRunning(t *testing.T) {
	var calls atomic.Int32
	active := make(chan struct{})
	stopped := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			serveRange(w, r, payload, `"one"`)
			return
		}
		if calls.Load() == 2 {
			close(active)
			<-r.Context().Done()
			close(stopped)
			return
		}
		t.Error("request after cancel")
	}))
	defer srv.Close()
	dir := private(t)
	e := openTest(t, dir, srv, Options{Retries: 3})
	j := add(t, e, Spec{URL: srv.URL, Name: "file"})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx, j.ID) }()
	select {
	case <-active:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := e.Control(j.ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("server connection not closed")
	}
	if err := e.Run(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || state(t, e, j.ID, "cancelled").Retries != 0 {
		t.Fatal("cancel retried")
	}
	absent(t, filepath.Join(dir, j.Name))
	absent(t, filepath.Join(dir, stageName(j.ID)))
}

func TestRetryBounds(t *testing.T) {
	for _, mode := range []string{"reset", "exhaust", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				if mode == "reset" {
					if n == 1 {
						c, _, err := w.(http.Hijacker).Hijack()
						if err != nil {
							t.Error(err)
							return
						}
						defer c.Close()
						if err = c.(*net.TCPConn).SetLinger(0); err != nil {
							t.Error(err)
						}
						return
					}
					_, _ = io.WriteString(w, "ok")
					return
				}
				if mode == "deadline" {
					w.Header().Set("Retry-After", "20")
				}
				w.WriteHeader(503)
			}))
			defer srv.Close()
			e := openTest(t, private(t), srv, Options{Retries: 2, Timeout: 5 * time.Second})
			j := add(t, e, Spec{URL: srv.URL, Name: "file"})
			err := e.Run(t.Context(), j.ID)
			want := map[string]int32{"reset": 2, "exhaust": 3, "deadline": 1}[mode]
			if (err == nil) != (mode == "reset") || calls.Load() != want {
				t.Fatalf("%v calls=%d", err, calls.Load())
			}
			final := "failed"
			if mode == "reset" {
				final = "complete"
			}
			if state(t, e, j.ID, final).Retries != int(want-1) {
				t.Fatal("incorrect retry count")
			}
		})
	}
}

func TestWatchAfterConflictAndNewArrivals(t *testing.T) {
	dir := private(t)
	var calls atomic.Int32
	var e *Engine
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n < 4 {
			if _, err := e.Add(Spec{URL: "http://" + r.Host + "/new", Name: fmt.Sprint(n), Priority: 10}); err != nil {
				t.Error(err)
			}
		}
		if n == 2 && r.URL.Path != "/low" {
			t.Error("new arrival overtook queued job")
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()
	e = openTest(t, dir, srv, Options{Jobs: 1})
	high := add(t, e, Spec{URL: srv.URL, Name: "high", Priority: 10})
	low := add(t, e, Spec{URL: srv.URL + "/low", Name: "low", Priority: -10})
	var once sync.Once
	e.fault = func(p string) error {
		if p == "before-link" {
			once.Do(func() {
				if err := os.WriteFile(filepath.Join(dir, high.Name), []byte("older"), 0600); err != nil {
					t.Error(err)
				}
			})
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- e.Watch(ctx, func(context.Context) error { return nil }, nil) }()
	for calls.Load() < 5 && ctx.Err() == nil {
		time.Sleep(10 * time.Millisecond)
	}
	if ctx.Err() != nil {
		t.Fatal("queue stalled")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	state(t, e, high.ID, "failed")
	state(t, e, low.ID, "complete")
	assertFile(t, dir, high.Name, []byte("older"))
}

func TestMonitorReadFailure(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	e := openTest(t, private(t), srv, Options{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := e.db.Exec("ALTER TABLE jobs RENAME TO unavailable"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error)
	reported := make(chan error, 1)
	go e.watch(ctx, "missing", cancel, func(err error) { reported <- err }, done)
	if err := <-done; !errors.Is(err, ErrDisk) || !errors.Is(<-reported, ErrDisk) || ctx.Err() != context.Canceled {
		t.Fatal("monitor lost a read failure", err)
	}
}

func TestUnclaimedAtShutdown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected request")
	}))
	defer srv.Close()
	e := openTest(t, private(t), srv, Options{})
	j := add(t, e, Spec{URL: srv.URL, Name: "unclaimed"})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	conn, err := e.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	wait := e.db.Stats().WaitCount
	done := make(chan error, 1)
	var batch sync.WaitGroup
	batch.Add(1)
	go func() { done <- e.runJob(ctx, j.ID, func(error) {}, func() {}, &batch) }()
	deadline := time.Now().Add(5 * time.Second)
	for e.db.Stats().WaitCount == wait {
		if time.Now().After(deadline) {
			t.Fatal("worker did not wait")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	conn.Close()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	state(t, e, j.ID, "queued")
}

func TestDiskFailureDuringControl(t *testing.T) {
	for _, action := range []string{"pause", "cancel"} {
		for _, stage := range []string{"before-check", "after-write"} {
			t.Run(action+"/"+stage, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					serveRange(w, r, payload, `"stable"`)
				}))
				defer srv.Close()
				e := openTest(t, private(t), srv, Options{Jobs: 1})
				j := add(t, e, Spec{URL: srv.URL, Name: "file", Parts: 2})
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				var hit atomic.Bool
				e.fault = func(step string) error {
					if step == stage && hit.CompareAndSwap(false, true) {
						if _, err := e.Control(j.ID, action); err != nil {
							t.Error(err)
						}
						return ErrDisk
					}
					return nil
				}
				if err := e.Watch(ctx, func(context.Context) error { return nil }, nil); !errors.Is(err, ErrDisk) {
					t.Errorf("storage failure lost: %v", err)
				}
				state(t, e, j.ID, map[string]string{"pause": "paused", "cancel": "cancelled"}[action])
			})
		}
	}
}

func TestWatchRefillAndShutdown(t *testing.T) {
	t.Run("explicit", func(t *testing.T) { watchShutdown(t, false) })
	t.Run("disk_error", func(t *testing.T) { watchShutdown(t, true) })
}

func watchShutdown(t *testing.T, fatal bool) {
	dir := private(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, "response")
	}))
	defer srv.Close()
	e := openTest(t, dir, srv, Options{Jobs: 2})
	first := add(t, e, Spec{URL: srv.URL + "/first", Name: "first"})
	paused := add(t, e, Spec{URL: srv.URL + "/resumed", Name: "resumed"})
	if _, err := e.Control(paused.ID, "pause"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	entered, hold, stopping := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	defer release()
	var publishes atomic.Int32
	e.fault = func(phase string) error {
		if phase == "before-link" {
			switch publishes.Add(1) {
			case 1:
				close(entered)
				<-hold
			case 4:
				// Keep the only connection busy until admission has stopped.
				conn, err := e.db.Conn(ctx)
				if err != nil {
					t.Error(err)
				} else {
					go func() {
						select {
						case <-stopping:
						case <-ctx.Done():
						}
						conn.Close()
					}()
				}
				return ErrDisk
			}
		}
		return nil
	}
	live, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- e.Watch(live, func(context.Context) error { return nil }, func() { close(stopping) })
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("first worker stalled")
	}
	later := add(t, e, Spec{URL: srv.URL + "/later", Name: "later"})
	for _, j := range []Job{later, paused} {
		if j.ID == paused.ID {
			if _, err := e.Control(j.ID, "resume"); err != nil {
				t.Fatal(err)
			}
		}
		for {
			job, err := e.Get(j.ID)
			if err != nil || ctx.Err() != nil {
				t.Fatal("spare worker did not make progress", err)
			}
			if job.State == "complete" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	state(t, e, first.ID, "publishing")
	if calls.Load() != 3 || publishes.Load() != 3 {
		t.Fatal("work repeated")
	}
	want := context.Canceled
	if fatal {
		want = ErrDisk
		add(t, e, Spec{URL: srv.URL + "/error", Name: "error"})
	} else {
		stop()
	}
	select {
	case <-stopping:
	case <-ctx.Done():
		t.Fatal("shutdown waited for worker before stopping listener")
	}
	if err := e.Run(ctx, ""); !errors.Is(err, ErrBusy) {
		t.Fatal("released worker lock before final write", err)
	}
	release()
	if err := <-done; !errors.Is(err, want) {
		t.Fatal(err)
	}
}

func TestPinCleanup(t *testing.T) {
	dir := private(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	e := openTest(t, dir, srv, Options{})
	j := add(t, e, Spec{URL: srv.URL, Name: "later"})
	f, err := e.openStage(j.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := e.root.Link(stageName(j.ID), stageName(j.ID)+".verified"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Control(j.ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	absent(t, filepath.Join(dir, stageName(j.ID)))
	absent(t, filepath.Join(dir, stageName(j.ID)+".verified"))
}

func TestJournalLinks(t *testing.T) {
	dir := private(t)
	e, err := openStorage(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer e.root.Close()
	if err := os.WriteFile(filepath.Join(dir, "other"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"queue.db-journal", "queue.db-wal", "queue.db-shm", "control.lock"} {
		if err := e.checkPrivate(file); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(privateDir, file)
		if err := e.root.Link("other", path); err != nil {
			t.Fatal(err)
		}
		if err := e.checkPrivate(file); !errors.Is(err, ErrName) {
			t.Fatalf("linked journal allowed %v", err)
		}
		if err := e.root.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestConcurrentOpenAndControl(t *testing.T) {
	dir := private(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serveRange(w, r, payload, `"x"`) }))
	defer srv.Close()
	e := openTest(t, dir, srv, Options{})
	j := add(t, e, Spec{URL: srv.URL, Name: "concurrent"})
	var mode string
	if err := e.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "truncate" {
		t.Fatalf("journal mode %s: %v", mode, err)
	}
	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			if err := e.change("UPDATE jobs SET priority=1-priority WHERE id=?", j.ID); err != nil {
				done <- err
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	defer func() {
		close(stop)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	for i := range 36 {
		other, err := Open(dir, Options{})
		if err != nil {
			t.Fatalf("concurrent open %d: %v", i, err)
		}
		_, err = other.Control(j.ID, []string{"pause", "resume"}[i%2])
		closeErr := other.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("control %d: %v, %v", i, err, closeErr)
		}
	}
	state(t, e, j.ID, "queued")
}

// A commit holds its connection through several flushes. Readers of a running daemon must not queue behind it.
func TestReadsDuringCommit(t *testing.T) {
	dir := private(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	e := openTest(t, dir, srv, Options{})
	j := add(t, e, Spec{URL: srv.URL, Name: "listed"})
	if _, err := e.Control(j.ID, "pause"); err != nil {
		t.Fatal(err)
	}
	ended := add(t, e, Spec{URL: srv.URL, Name: "ended"})
	if _, err := e.Control(ended.ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- e.Watch(ctx, func(context.Context) error { close(ready); return nil }, nil) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatal(err)
	}
	tx, err := e.beginWrite()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec("UPDATE jobs SET priority=7 WHERE id=?", j.ID); err != nil {
		t.Fatal(err)
	}
	read := make(chan string, 1)
	go func() {
		jobs, listErr := e.List()
		one, getErr := e.Get(j.ID)
		window, windowErr := e.Queue()
		page, pageErr := e.Older(ended.ID)
		read <- fmt.Sprint(len(jobs), listErr, one.Priority, getErr, len(window.Jobs), window.Counts, windowErr, len(page.Jobs), pageErr)
	}()
	select {
	case got := <-read:
		if got != "2 <nil> 0 <nil> 2 {1 0 0 0 1} <nil> 0 <nil>" {
			t.Error("uncommitted or missing row", got)
		}
	case <-time.After(2 * time.Second):
		t.Error("readers waited for the writer")
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if one, err := e.Get(j.ID); err != nil || one.Priority != 7 {
		t.Fatal("commit not visible", one, err)
	}
	stop()
	if err = <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	// Released versions open the queue at rest, so it goes back to the format they use.
	var mode string
	if err = e.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "truncate" {
		t.Fatal("journal mode after the daemon", mode, err)
	}
	absent(t, filepath.Join(dir, privateDir, "queue.db-wal"))
	if one, err := e.Get(j.ID); err != nil || one.Priority != 7 {
		t.Fatal("commit lost", one, err)
	}
}

// holdJournal keeps SQLite from removing the journal until release. On Windows the peer's open handle does, as
// after any write by another process. Elsewhere the directory refuses the removal.
func holdJournal(t *testing.T, dir string) (release func()) {
	t.Helper()
	release = func() {}
	if runtime.GOOS != "windows" {
		if os.Geteuid() == 0 {
			t.Skip("root removes files from any directory")
		}
		private := filepath.Join(dir, privateDir)
		if err := os.Chmod(private, 0500); err != nil {
			t.Fatal(err)
		}
		release = func() {
			if err := os.Chmod(private, 0700); err != nil {
				t.Error(err)
			}
		}
		t.Cleanup(release)
	}
	err := os.Remove(filepath.Join(dir, privateDir, "queue.db-journal"))
	if err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatal("journal is not held", err)
	}
	t.Log("held:", err)
	return release
}

// checkFormat compares the file with what the engine relies on, and opens the queue like another process.
func checkFormat(t *testing.T, e *Engine, dir string, wal bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, privateDir, "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	version, want := data[18], byte(1)
	if wal {
		want = 2
	}
	if version != want || e.snapshots.Load() != wal {
		t.Error("format in the file, snapshot reads, want log", version, e.snapshots.Load(), wal)
	}
	other, err := Open(dir, Options{})
	if err != nil {
		t.Fatal("another process cannot open the queue", err)
	}
	if err = other.Close(); err != nil {
		t.Fatal(err)
	}
}

// A daemon starts while another process that has written to the queue still has it open.
func TestDaemonBesidePeer(t *testing.T) {
	dir := private(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	peer := openTest(t, dir, srv, Options{})
	j := add(t, peer, Spec{URL: srv.URL, Name: "shared"})
	if _, err := peer.Control(j.ID, "pause"); err != nil {
		t.Fatal(err)
	}
	daemon := func(wal bool, started func()) {
		t.Helper()
		e := openTest(t, dir, srv, Options{})
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		ready, done := make(chan struct{}), make(chan error, 1)
		go func() { done <- e.Watch(ctx, func(context.Context) error { close(ready); return nil }, nil) }()
		select {
		case <-ready:
		case err := <-done:
			t.Fatal("daemon did not start", err)
		}
		started()
		checkFormat(t, e, dir, wal)
		before := state(t, e, j.ID, "paused").Priority
		if err := e.change("UPDATE jobs SET priority=priority+1 WHERE id=?", j.ID); err != nil {
			t.Fatal(err)
		}
		if got := state(t, e, j.ID, "paused").Priority; got != before+1 {
			t.Error("commit not visible", got)
		}
		stop()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal("daemon failed", err)
		}
		checkFormat(t, e, dir, false)
		if err := e.Close(); err != nil {
			t.Fatal(err)
		}
	}
	daemon(false, holdJournal(t, dir))
	if got := state(t, peer, j.ID, "paused").Priority; got != 1 {
		t.Error("peer does not see the commit", got)
	}
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	daemon(true, func() {})
}

// The change of format commits by removing the journal. If that fails, the file, its journal and the
// connection disagree, and every later access fails until the change is undone.
func TestUnfinishedJournalChange(t *testing.T) {
	dir := private(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	peer := openTest(t, dir, srv, Options{})
	j := add(t, peer, Spec{URL: srv.URL, Name: "shared"})
	e := openTest(t, dir, srv, Options{})
	release := holdJournal(t, dir)
	var mode string
	err := e.db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode)
	if err == nil {
		t.Fatal("change succeeded with a held journal")
	}
	t.Log("change:", mode, err)
	if err := e.shareReads(); err != nil {
		t.Fatal(err)
	}
	release()
	checkFormat(t, e, dir, false)
	state(t, e, j.ID, "queued")
	state(t, peer, j.ID, "queued")
}

// refuseMemory stops SQLite from opening the shared memory of a database until release, as some network shares do.
func refuseMemory(t *testing.T, dir, file string) (release func()) {
	t.Helper()
	path := filepath.Join(dir, privateDir, file+"-shm")
	var err error
	if runtime.GOOS == "windows" {
		err = os.Mkdir(path, 0700)
	} else {
		err = os.Symlink("held", path)
	}
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(path); err != nil {
			t.Error(err)
		}
	}
}

// A write-ahead log needs shared memory, which SQLite first asks for after the change of format has committed.
func TestDaemonWithoutSharedMemory(t *testing.T) {
	dir := private(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	e := openTest(t, dir, srv, Options{})
	j := add(t, e, Spec{URL: srv.URL, Name: "shared"})
	if _, err := e.Control(j.ID, "pause"); err != nil {
		t.Fatal(err)
	}
	release := refuseMemory(t, dir, "queue.db")
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- e.Watch(ctx, func(context.Context) error { close(ready); return nil }, nil) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatal("daemon did not start", err)
	}
	if err := e.change("UPDATE jobs SET priority=7 WHERE id=?", j.ID); err != nil {
		t.Fatal(err)
	}
	release()
	checkFormat(t, e, dir, false)
	if got := state(t, e, j.ID, "paused").Priority; got != 7 {
		t.Error("commit not visible", got)
	}
	stop()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal("daemon failed", err)
	}
	checkFormat(t, e, dir, false)
}

func TestSharedMemoryProbe(t *testing.T) {
	dir := private(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	e := openTest(t, dir, srv, Options{})
	// A daemon killed during the check leaves its files.
	for _, file := range []string{"probe.db", "probe.db-wal"} {
		if err := os.WriteFile(filepath.Join(dir, privateDir, file), []byte("left"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if !e.sharesMemory() {
		t.Error("shared memory not found")
	}
	left, err := filepath.Glob(filepath.Join(dir, privateDir, "probe*"))
	if err != nil || len(left) != 0 {
		t.Error("files left", left, err)
	}
	if err := os.MkdirAll(filepath.Join(dir, privateDir, "probe.db-shm", "held"), 0700); err != nil {
		t.Fatal(err)
	}
	if e.sharesMemory() {
		t.Error("shared memory found")
	}
}

// The queue of a killed daemon keeps its log. It has to open after a move to storage without shared memory.
func TestLogWithoutSharedMemory(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	from, to := private(t), private(t)
	killed := openTest(t, from, srv, Options{})
	if err := killed.shareReads(); err != nil {
		t.Fatal(err)
	}
	defer killed.restoreJournal()
	j := add(t, killed, Spec{URL: srv.URL, Name: "logged"})
	e := openTest(t, to, srv, Options{})
	e.db.SetMaxIdleConns(-1)
	for _, file := range []string{"queue.db", "queue.db-wal"} {
		data, err := os.ReadFile(filepath.Join(from, privateDir, file))
		if err != nil || len(data) == 0 {
			t.Fatal("no log to move", file, err)
		}
		if err = os.WriteFile(filepath.Join(to, privateDir, file), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	release := refuseMemory(t, to, "queue.db")
	state(t, e, j.ID, "queued")
	release()
	checkFormat(t, e, to, false)
}

// SQLite does not wait for another writer when it changes the format.
func TestJournalChangeWaits(t *testing.T) {
	dir := private(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	e := openTest(t, dir, srv, Options{})
	peer := openTest(t, dir, srv, Options{})
	if _, err := peer.db.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	time.AfterFunc(200*time.Millisecond, func() {
		_, err := peer.db.Exec("ROLLBACK")
		done <- err
	})
	if err := e.shareReads(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	checkFormat(t, e, dir, true)
	e.restoreJournal()
	checkFormat(t, e, dir, false)
}

// SQLite polls for a lock at most ten times a second, so a reader can miss every gap between two commits.
func TestReaderSignal(t *testing.T) {
	dir := private(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	writer := openTest(t, dir, srv, Options{})
	add(t, writer, Spec{URL: srv.URL, Name: "waiting"})
	// Hold the lock like an endless series of commits, until a reader asks the workers to pause.
	blocked := func(read func() error) {
		t.Helper()
		tx, err := writer.beginWrite()
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- read() }()
		end := time.Now().Add(3 * time.Second)
		for asked := false; !asked; time.Sleep(time.Millisecond) {
			f, err := writer.lock("control.lock")
			if asked = errors.Is(err, ErrBusy); err == nil {
				f.Close()
			} else if !asked {
				t.Fatal(err)
			}
			if time.Now().After(end) {
				t.Error("reader did not ask the workers to pause")
				break
			}
		}
		if err = tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		if err = <-done; err != nil {
			t.Fatal(err)
		}
		if err = takeTurn(writer, t.Context()); err != nil {
			t.Fatal("signal retained", err)
		}
	}
	var other *Engine
	blocked(func() (err error) {
		other, err = Open(dir, Options{})
		return err
	})
	defer other.Close()
	blocked(func() error {
		jobs, err := other.List()
		if err == nil && len(jobs) != 1 {
			err = ErrState
		}
		return err
	})
	blocked(func() error {
		q, err := other.Queue()
		if err == nil && len(q.Jobs) != 1 {
			err = ErrState
		}
		return err
	})
	blocked(func() error {
		if _, err := other.Older("missing"); !errors.Is(err, ErrState) {
			return fmt.Errorf("older page: %w", err)
		}
		return nil
	})
	dropHistory(t, writer)
	blocked(other.prepareHistory)
	checkCounts(t, other)
}

// Requests that follow each other closely leave gaps far shorter than any polling interval.
func TestWorkerTurn(t *testing.T) {
	dir := private(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	worker := openTest(t, dir, srv, Options{})
	control := openTest(t, dir, srv, Options{})
	j := add(t, worker, Spec{URL: srv.URL, Name: "crowded"})
	busy := func() error {
		f, err := control.controlLock(t.Context())
		if err != nil {
			return err
		}
		defer f.Close()
		tx, err := control.beginWrite()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		time.Sleep(150 * time.Millisecond)
		return nil
	}
	stop, started, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		err := busy()
		close(started)
		for err == nil {
			select {
			case <-stop:
				done <- nil
				return
			default:
				err = busy()
			}
		}
		done <- err
	}()
	<-started
	for range 5 {
		start := time.Now()
		if err := worker.change("UPDATE jobs SET priority=1-priority WHERE id=?", j.ID); err != nil {
			t.Error("worker failed behind control requests", err)
			break
		}
		if wait := time.Since(start); wait > 2*time.Second {
			t.Error("worker waited for", wait)
			break
		}
	}
	close(stop)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Slow storage and many jobs can keep a worker behind the others for longer than a control request may take.
func TestWorkerQueue(t *testing.T) {
	dir := private(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	e := openTest(t, dir, srv, Options{})
	j := add(t, e, Spec{URL: srv.URL, Name: "queued"})
	tx, err := e.beginWrite()
	if err != nil {
		t.Fatal(err)
	}
	const workers = 4
	done := make(chan error, workers)
	for range workers {
		go func() { done <- e.change("UPDATE jobs SET priority=priority+1 WHERE id=?", j.ID) }()
	}
	time.Sleep(100 * time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err = takeTurn(e, ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Error("cancelled worker kept waiting", err)
	}
	time.Sleep(6500 * time.Millisecond)
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	for range workers {
		if err = <-done; err != nil {
			t.Error("worker failed behind the other workers", err)
		}
	}
	if j, err = e.Get(j.ID); err != nil || j.Priority != workers {
		t.Fatal("lost write", j, err)
	}
}

func takeTurn(e *Engine, ctx context.Context) error {
	tx, err := e.turn(ctx)
	if err != nil {
		return err
	}
	return tx.Rollback()
}

func TestControlSignal(t *testing.T) {
	if dir := os.Getenv("JD2J_TEST_CONTROL_DIR"); dir != "" {
		e, err := Open(dir, Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer e.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		if err = takeTurn(e, ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("worker ignored another process", err)
		}
		return
	}
	dir := private(t)
	e, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	lock, err := e.controlLock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestControlSignal$")
	cmd.Env = append(os.Environ(), "JD2J_TEST_CONTROL_DIR="+dir)
	out, err := cmd.CombinedOutput()
	if release := lock.Close(); release != nil || err != nil {
		t.Fatal(release, err, string(out))
	}
	if err = takeTurn(e, ctx); err != nil {
		t.Fatal("signal retained", err)
	}
}

func TestControlBusy(t *testing.T) {
	dir := private(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	first := openTest(t, dir, srv, Options{})
	other := openTest(t, dir, srv, Options{})
	j := add(t, first, Spec{URL: srv.URL, Name: "blocked"})
	if _, err := other.db.Exec("PRAGMA busy_timeout=1"); err != nil {
		t.Fatal(err)
	}
	if _, err := first.db.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	release := make(chan error, 1)
	go func() {
		wait, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		var observed error
		for wait.Err() == nil {
			f, err := first.lock("control.lock")
			if errors.Is(err, ErrBusy) {
				ctx, end := context.WithTimeout(wait, 100*time.Millisecond)
				observed = takeTurn(first, ctx)
				end()
				break
			}
			if err != nil {
				observed = err
				break
			}
			f.Close()
			time.Sleep(time.Millisecond)
		}
		if !errors.Is(observed, context.DeadlineExceeded) {
			observed = fmt.Errorf("no worker handoff: %v", observed)
		} else {
			observed = nil
		}
		_, err := first.db.Exec("ROLLBACK")
		release <- errors.Join(observed, err)
	}()
	paused, err := other.Control(j.ID, "pause")
	if rollback := <-release; rollback != nil {
		t.Fatal(rollback)
	}
	if err != nil || paused.State != "paused" {
		t.Fatal("control lost during a brief lock", err)
	}
	state(t, first, j.ID, "paused")
}
