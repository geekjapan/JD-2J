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

// The attribute is for the queue. A published file keeps the inode of its working file.
func TestPublishedFileAttribute(t *testing.T) {
	payload := []byte("published")
	dir := private(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serveRange(w, r, payload, `"a"`) }))
	defer srv.Close()
	e := openTest(t, dir, srv, Options{})
	add(t, e, Spec{URL: srv.URL, Name: "out"})
	marked := func(name string) bool {
		f, err := e.root.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		flags, err := unix.IoctlGetInt(int(f.Fd()), unix.FS_IOC_GETFLAGS)
		if err != nil {
			t.Skip("no file attributes here", err)
		}
		return flags&noAtime != 0
	}
	if marked(".") || !marked(privateDir) {
		t.Skip("the attribute does not tell the queue from the destination here")
	}
	if err := e.Run(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if marked("out") {
		t.Error("published file keeps the attribute of the queue")
	}
}
