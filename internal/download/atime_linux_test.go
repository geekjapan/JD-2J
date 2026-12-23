package download

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestReadsKeepAccessTime(t *testing.T) {
	dir := private(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	e := openTest(t, dir, srv, Options{})
	j := add(t, e, Spec{URL: srv.URL, Name: "listed"})
	if _, err := e.Control(j.ID, "pause"); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(filepath.Join(dir, privateDir), unix.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = unix.IoctlGetInt(fd, unix.FS_IOC_GETFLAGS)
	unix.Close(fd)
	if err != nil {
		t.Skip("no file attributes here", err)
	}
	accessed := func(name string) unix.Timespec {
		var s unix.Stat_t
		if err := unix.Stat(filepath.Join(dir, privateDir, name), &s); err != nil {
			t.Fatal(err)
		}
		return s.Atim
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	checked := make(chan struct{})
	go func() {
		done <- e.Watch(ctx, func(context.Context) error { <-checked; return nil }, nil)
	}()
	for !e.snapshots.Load() {
		if t.Context().Err() != nil {
			t.Fatal("no snapshots")
		}
		time.Sleep(time.Millisecond)
	}
	before := map[string]unix.Timespec{}
	for round := range 2 {
		if err := e.change("UPDATE jobs SET priority=priority+1 WHERE id=?", j.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
		if _, err := e.List(); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"queue.db", "queue.db-wal"} {
			if at := accessed(name); round == 0 {
				before[name] = at
			} else if at != before[name] {
				t.Error("reading changed the access time of", name)
			}
		}
	}
	close(checked)
	stop()
	<-done
}
