package download

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// refuseNewer reads the log without SQLite. Every expected version here is what SQLite reads from the same files.
func TestLoggedVersionMatchesSQLite(t *testing.T) {
	const several = "BEGIN; PRAGMA user_version=99; INSERT INTO x VALUES(randomblob(2*$size)); COMMIT; "
	// More pages than the cache holds, so some reach the log before the transaction ends.
	const spill = "BEGIN; PRAGMA user_version=99; WITH n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<12) INSERT INTO x SELECT randomblob($size) FROM n; "
	for _, c := range []struct {
		name, before, last string
		grows              bool // Without growth, the last step leaves older frames behind its own.
	}{
		{"only in the log", several, "INSERT INTO x VALUES(1)", true},
		{"reused after a checkpoint", "PRAGMA user_version=7; PRAGMA user_version=8; PRAGMA user_version=9; PRAGMA wal_checkpoint(RESTART)", "PRAGMA user_version=4", false},
		{"spilled before a commit", "PRAGMA user_version=5", spill, true},
		{"overwritten after a rollback", "PRAGMA user_version=5; " + spill + "ROLLBACK", "PRAGMA user_version=6", false},
	} {
		for _, size := range []int{512, 4096, 65536} {
			t.Run(fmt.Sprintf("%s/%d", c.name, size), func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "queue.db")
				db, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				db.SetMaxOpenConns(1)
				run := func(script string) {
					t.Helper()
					if _, err := db.Exec(strings.ReplaceAll(script, "$size", strconv.Itoa(size))); err != nil {
						t.Fatal(err)
					}
				}
				read := func(suffix string) []byte {
					t.Helper()
					data, err := os.ReadFile(path + suffix)
					if err != nil {
						t.Fatal(err)
					}
					return data
				}
				run("PRAGMA page_size=$size; PRAGMA journal_mode=wal; PRAGMA synchronous=OFF; PRAGMA wal_autocheckpoint=0; PRAGMA cache_size=1; CREATE TABLE x(d); PRAGMA user_version=3; PRAGMA wal_checkpoint(TRUNCATE)")
				run(c.before)
				short := len(read("-wal"))
				run(c.last)
				main, log := read(""), read("-wal")
				if len(log) > short != c.grows {
					t.Fatalf("the log went from %d to %d bytes", short, len(log))
				}
				compareLogs(t, main, log, size)
			})
		}
	}
}

// compareLogs cuts the log around every header and page, then damages one byte of each field.
func compareLogs(t *testing.T, main, log []byte, size int) {
	t.Helper()
	dir, seen, files := t.TempDir(), map[int]int{}, 0
	compare := func(what string, at int, log []byte) {
		t.Helper()
		files++
		want := sqliteVersion(t, filepath.Join(dir, fmt.Sprint(files, ".db")), main, log)
		got := loggedVersion(bytes.NewReader(log))
		if got == 0 { // The log has no version, so the main file decides.
			got = sqliteVersion(t, filepath.Join(dir, fmt.Sprint(files, "-main.db")), main, nil)
		}
		if got != want {
			t.Errorf("%s at %d of %d: version %d, SQLite reads %d", what, at, len(log), got, want)
		}
		seen[want]++
	}
	damage := func(at int) {
		broken := bytes.Clone(log)
		broken[at] ^= 0x41
		compare("damaged", at, broken)
	}
	compare("whole", len(log), log)
	for _, at := range []int{0, 1, 31} {
		compare("cut", at, log[:at])
	}
	for _, at := range []int{0, 3, 11, 16, 24} { // magic, page size, salt, checksum
		damage(at)
	}
	for start := 32; start < len(log); start += 24 + size {
		for _, at := range []int{0, 1, 23, 24, 24 + 64, 24 + size/2, 24 + size - 1} {
			compare("cut", start+at, log[:start+at])
		}
		for _, at := range []int{3, 7, 8, 15, 16, 24 + 63, 24 + size - 1} { // page, commit, salts, checksum, version, data
			damage(start + at)
		}
	}
	t.Log(files, "files, versions", seen)
}

func sqliteVersion(t *testing.T, path string, main, log []byte) (version int) {
	t.Helper()
	files := map[string][]byte{path: main, path + "-wal": log}
	for name, data := range files {
		if err := os.WriteFile(name, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// The files are thrown away, so closing them must not wait for the disk.
	_, err = db.Exec("PRAGMA synchronous=OFF")
	if err == nil {
		err = db.QueryRow("PRAGMA user_version").Scan(&version)
	}
	if closed := db.Close(); err != nil || closed != nil {
		t.Fatal(err, closed)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(path + suffix); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	return version
}
