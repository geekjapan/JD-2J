//go:build darwin || linux

package download

import (
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestPrivatePermissions(t *testing.T) {
	for _, name := range []string{".", privateDir, filepath.Join(privateDir, "queue.db")} {
		dir := private(t)
		e, err := Open(dir, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, name), 0777); err != nil {
			t.Fatal(err)
		}
		if _, err = Open(dir, Options{}); !errors.Is(err, ErrName) {
			t.Fatalf("unsafe permissions allowed for %s: %v", name, err)
		}
		want := map[string]string{".": "shared", privateDir: "exposed"}[name]
		var refused *UnsafeDir
		if want != "" && (!errors.As(err, &refused) || refused.Problem != want || refused.Path != filepath.Join(dir, name)) {
			t.Fatalf("the refusal of %s does not name the problem: %+v", name, refused)
		}
	}
}

// SQLite removes its log when a daemon stops. A process that opens the queue at that moment can look a file up by
// name and then read its status with no link left.
func TestJournalRemovedDuringCheck(t *testing.T) {
	s, err := openStorage(private(t), false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.root.Close()
	path := filepath.Join(s.dir, privateDir, "queue.db-wal")
	var stop atomic.Bool
	done := make(chan error, 1)
	go func() {
		for !stop.Load() {
			if err := errors.Join(os.WriteFile(path, nil, 0600), os.Remove(path)); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	refused := 0
	const checks = 50_000
	for range checks {
		if err = s.checkPrivate("queue.db-wal"); err != nil {
			refused++
		}
	}
	stop.Store(true)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if refused != 0 {
		t.Errorf("refused %d of %d checks, last %v", refused, checks, err)
	}
}
