package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
