//go:build darwin || linux

package download

import (
	"errors"
	"os"
	"path/filepath"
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
	}
}
