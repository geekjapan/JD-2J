package main

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/geekjapan/JD-2J/internal/download"
)

func TestExplainFailures(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/down" {
			w.WriteHeader(503)
		}
		if r.URL.Path == "/cut" {
			w.Header().Set("Content-Length", "80")
		}
		_, _ = w.Write([]byte("jd2j"))
	}))
	defer srv.Close()
	get := func(name, path string, more ...string) string {
		args := append([]string{"get", "-dir", dir, "-fixture-origin", srv.URL, "-retries", "1", "-name", name}, more...)
		err := run(t.Context(), append(args, srv.URL+path), io.Discard)
		if err == nil {
			return ""
		}
		return explain(err)
	}
	if text := get("a", "/file"); text != "" {
		t.Fatal(text)
	}
	for want, text := range map[string]string{
		"another -name": get("a", "/file"), "-sha256": get("b", "/file", "-sha256", strings.Repeat("0", 64)),
		"HTTP 503. The source": get("c", "/down"), "interrupted. The source": get("d", "/cut"),
	} {
		if !strings.Contains(text, want) {
			t.Errorf("%q does not mention %q", text, want)
		}
	}
}

// Without -size and -sha256 the source cannot be at fault, only the file on this machine.
func TestExplainChangedPartialFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const half = 1 << 20
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(2*half))
		_, _ = w.Write(make([]byte, half))
		w.(http.Flusher).Flush()
		if err := changePartial(dir, half); err != nil {
			t.Error(err)
		}
		_, _ = w.Write(make([]byte, half))
	}))
	defer srv.Close()
	err := run(t.Context(), []string{"get", "-dir", dir, "-fixture-origin", srv.URL, "-name", "a", srv.URL}, io.Discard)
	if err == nil {
		t.Fatal("published a changed file")
	}
	if text := explain(err); download.Reason(err.Error()) != "integrity" || !strings.Contains(text, "partial file") || !strings.Contains(text, "cancel") {
		t.Errorf("a changed partial file is explained as %q", text)
	}
}

// changePartial waits until the first part of the only transfer is on disk.
func changePartial(dir string, size int64) error {
	for range 1000 {
		names, err := filepath.Glob(filepath.Join(dir, ".jd2j", "*.part"))
		if err != nil {
			return err
		}
		if len(names) == 1 {
			f, err := os.OpenFile(names[0], os.O_RDWR, 0)
			if err != nil {
				return err
			}
			info, err := f.Stat()
			if err == nil && info.Size() >= size {
				_, err = f.WriteAt([]byte("changed"), 0)
				return errors.Join(err, f.Close())
			}
			if err = errors.Join(err, f.Close()); err != nil {
				return err
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	return errors.New("no partial file")
}

func TestCLI(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("jd2j")) }))
	defer srv.Close()
	var out bytes.Buffer
	for _, args := range [][]string{{"get", "-dir", dir, "-fixture-origin", srv.URL, "-size", "4", srv.URL + "/file?value=private"}, {"list", "-dir", dir}} {
		out.Reset()
		if err := run(t.Context(), args, &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), `"state":"complete"`) || strings.Contains(out.String(), "private") {
			t.Fatal(out.String())
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "file"))
	if err != nil || string(b) != "jd2j" {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"run", "-watch", "-batch"}, {"run", "-batch", "x"}, {"run", "-unexpected"}, {"get", "-dir", dir, "http://person:private@host/"}, {"add", "-dir", dir, "-name", "../x", srv.URL}, {"status"}, {"run", "a", "b"}} {
		if err := run(t.Context(), args, &out); err == nil || strings.Contains(err.Error(), "private") {
			t.Fatal("bad input accepted or leaked")
		}
	}
}
