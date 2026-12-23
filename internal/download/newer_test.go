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

// A daemon that is killed leaves its log and the index of the log. A copy or a restore may lack the index.
func TestNewerSchemaInWriteAheadLog(t *testing.T) {
	t.Run("killed", func(t *testing.T) { refuseLog(t, "", "-wal", "-shm") })
	t.Run("restored", func(t *testing.T) { refuseLog(t, "", "-wal") })
}

// The version is only in the log, with the old one still in the main file.
func refuseLog(t *testing.T, files ...string) {
	source, dir := private(t), private(t)
	for _, folder := range []string{source, dir} {
		e, err := Open(folder, Options{})
		if err != nil || e.Close() != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(source, privateDir, "queue.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("PRAGMA journal_mode=wal; PRAGMA wal_autocheckpoint=0; PRAGMA user_version=99"); err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(dir, privateDir, "queue.db")
	before := map[string][]byte{}
	for _, suffix := range files {
		if before[suffix], err = os.ReadFile(path + suffix); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(copied+suffix, before[suffix], 0600); err != nil {
			t.Fatal(err)
		}
	}
	if e, err := Open(dir, Options{}); err == nil {
		e.Close()
		t.Fatal("opened a newer queue")
	} else if !strings.Contains(err.Error(), "newer") || !strings.Contains(err.Error(), "99") {
		t.Errorf("version mismatch reported as %q", err)
	}
	for suffix, want := range before {
		if got, err := os.ReadFile(copied + suffix); err != nil || !bytes.Equal(got, want) {
			t.Errorf("queue.db%s was changed (%v)", suffix, err)
		}
	}
}
