package download

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewerSchemaIsNamedAndUntouched(t *testing.T) {
	for _, mode := range []string{"delete", "wal"} {
		t.Run(mode, func(t *testing.T) {
			dir := private(t)
			e, err := Open(dir, Options{})
			if err != nil || e.Close() != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, privateDir, "queue.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec("PRAGMA user_version=99; PRAGMA journal_mode=" + mode); err != nil || db.Close() != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			e, err = Open(dir, Options{})
			if err == nil {
				e.Close()
				t.Fatal("opened a newer queue")
			}
			if !strings.Contains(err.Error(), "newer") || !strings.Contains(err.Error(), "99") || !strings.Contains(err.Error(), "backup") {
				t.Errorf("version mismatch reported as %q", err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Error("newer queue was changed", err)
			}
			if left, err := filepath.Glob(path + "-*"); err != nil || len(left) != 0 {
				t.Error("left journal files beside a newer queue", left, err)
			}
		})
	}
}
