package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
