package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/geekjapan/JD-2J/internal/download"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

func TestRegistryErrors(t *testing.T) {
	for in, want := range map[error]error{download.ErrDisk: api.Unavailable, download.ErrState: api.Conflict, api.Denied: api.Denied} {
		if got := publicError(in); got != want {
			t.Fatalf("want %v, got %v", want, got)
		}
	}
}

func TestInspectionCLI(t *testing.T) {
	const query = `{"url":"https://source.example/in","method":"check_availability","replay":{"steps":[{"url":"https://source.example/in","code":200}],"clock_ms":1}}`
	var out bytes.Buffer
	call := func(input string, args ...string) error {
		t.Helper()
		out.Reset()
		return run(t.Context(), append([]string{"inspect"}, args...), strings.NewReader(input), &out)
	}
	if err := call(query + "\n"); err != nil || !json.Valid(out.Bytes()) || !strings.Contains(out.String(), `"status":"ok"`) {
		t.Fatal(err, out.String())
	}
	for _, path := range []string{`/\ud83d\ude80`, `/\ufffd`, "/�", `/\\ud800`} {
		if err := call(strings.ReplaceAll(query, "/in", path)); err != nil {
			t.Fatalf("valid string %q: %v", path, err)
		}
	}
	for _, path := range []string{`/\ud800`, `/\uDc00`, `/\ud800a`, `/\ud800\ud801`, `/\ud800\\udc00`, `/\udfff\ud800`} {
		if err := call(strings.ReplaceAll(query, "/in", path)); !errors.Is(err, api.Invalid) || out.Len() != 0 {
			t.Fatalf("unpaired surrogate %q: %v", path, err)
		}
	}
	for key, reason := range map[string]string{"cookie": "different_cookie", "url": "different_requests"} {
		wrong := strings.Replace(query, `"code":200`, `"code":200,"cookie":"session=private"`, 1)
		if key == "url" {
			wrong = strings.Replace(query, `/in","code"`, `/other","code"`, 1)
		}
		if err := publicError(call(wrong)); err == nil || err.Error() != reason || out.Len() != 0 {
			t.Fatal("lost mismatch category")
		}
	}
	for _, bad := range []string{
		"", query + query, "{" + `"secret":1,` + query[1:],
		"{" + `"url":"https://other.example",` + query[1:],
		strings.Replace(query, `"code":200`, `"code":200,"code":500`, 1),
		strings.Replace(query, `"replay"`, `"REPLAY"`, 1),
		strings.Replace(query, `"steps"`, `"ſteps"`, 1),
		strings.Replace(query, `"code":200`, `"code":200,"cookie":null`, 1),
		strings.Replace(strings.Replace(query, "/in", `/\ud800`, 1), "/in", "/�", 1),
		query + strings.Repeat(" ", api.MaxDocument),
		"\xff" + query,
	} {
		if err := call(bad); !errors.Is(err, api.Invalid) || out.Len() != 0 {
			t.Fatal("invalid JSON allowed", err)
		}
	}
	if err := call(query, "-live", "https://source.example"); !errors.Is(err, api.Denied) || out.Len() != 0 {
		t.Fatal("ambiguous network mode", err)
	}
	const local = "http://127.0.0.1:1"
	const ambiguous = `{"method":"check_availability","url":"http://127.0.0.1:1/in","re\u0070lay":null}`
	if err := call(ambiguous, "-live", local); !errors.Is(err, api.Invalid) || out.Len() != 0 {
		t.Fatal("null replay with live mode", err)
	}
	for _, args := range [][]string{{"-live", ""}, {"-live", local, "-live", local}} {
		if err := call(query, args...); !errors.Is(err, api.Invalid) || out.Len() != 0 {
			t.Fatal("invalid live origin flags", err)
		}
	}
	if err := call(query, "-runtime", "legacy"); !errors.Is(err, api.Unsupported) || out.Len() != 0 {
		t.Fatal("runtime fallback", err)
	}
}
