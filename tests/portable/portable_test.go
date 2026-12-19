//go:build portable_check

package portable

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

var folder = flag.String("bin-dir", "", "extracted, verified distribution")

func command(t *testing.T, name string, input any, success bool, args ...string) []byte {
	t.Helper()
	if !filepath.IsAbs(*folder) {
		t.Fatal("provide -bin-dir")
	}
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(*folder, name), args...)
	cmd.Dir = *folder
	home := t.TempDir()
	cmd.Env = []string{"PATH=" + home, "HOME=" + home, "USERPROFILE=" + home, "TMPDIR=" + home, "TEMP=" + home, "TMP=" + home}
	if input != nil {
		b, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stdin = bytes.NewReader(b)
	}
	data, err := cmd.Output()
	if ctx.Err() != nil || success != (err == nil) {
		t.Fatalf("%s success=%v err=%v", name, success, err)
	}
	if !success {
		e, ok := err.(*exec.ExitError)
		if !ok || e.ExitCode() != 1 {
			t.Fatalf("unexpected process failure: %v", err)
		}
		if len(data) == 0 {
			return e.Stderr
		}
	}
	return data
}

func TestPortableTransfer(t *testing.T) {
	data := make([]byte, 32<<20)
	for i := range data {
		data[i] = byte(i)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	for _, secure := range []bool{false, true} {
		var connections, requests, whole, redirects atomic.Int64
		both := make(chan struct{})
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if (r.TLS != nil) != secure || r.Method != "GET" {
				t.Error("unexpected protocol")
				w.WriteHeader(400)
				return
			}
			switch r.URL.Path {
			case "/jump":
				redirects.Add(1)
				http.Redirect(w, r, "/data", http.StatusTemporaryRedirect)
				return
			case "/corrupt":
				_, _ = w.Write([]byte("different"))
				return
			case "/left", "/right":
				if whole.Add(1) == 2 {
					close(both)
				}
				select {
				case <-both:
				case <-time.After(15 * time.Second):
					t.Error("jobs did not overlap")
					w.WriteHeader(408)
					return
				}
				w.Header().Set("Content-Length", strconv.Itoa(len(data)))
				_, _ = w.Write(data)
				return
			}
			if r.URL.Path != "/data" || r.Header.Get("Range") == "" {
				t.Error("unexpected protocol or request")
				w.WriteHeader(400)
				return
			}
			requests.Add(1)
			w.Header().Set("ETag", `"portable"`)
			http.ServeContent(w, r, "data.bin", time.Time{}, bytes.NewReader(data))
		}))
		srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				connections.Add(1)
			}
		}
		if secure {
			srv.StartTLS()
		} else {
			srv.Start()
		}
		defer srv.Close()
		options := []string{"get", "-fixture-origin", srv.URL, "-retries", "0"}
		if secure {
			cert := base64.StdEncoding.EncodeToString(srv.Certificate().Raw)
			command(t, "jd2j", nil, false, "get", "-dir", t.TempDir(), "-fixture-cert", cert, srv.URL+"/data")
			command(t, "jd2j", nil, false, "get", "-dir", t.TempDir(), "-fixture-origin", "https://files.example", "-fixture-cert", cert, srv.URL+"/data")
			if connections.Load() != 0 {
				t.Fatal("invalid fixture options reached the network")
			}
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			command(t, "jd2j", nil, false, append(options, "-dir", dir, srv.URL+"/data")...)
			if connections.Load() == 0 || requests.Load() != 0 {
				t.Fatal("untrusted TLS peer must be contacted and rejected before GET")
			}
			options = append(options, "-fixture-cert", cert)
		}
		for _, parts := range []string{"1", "4"} {
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			before := requests.Load()
			path := "/data"
			if parts == "4" {
				path = "/jump"
			}
			result := command(t, "jd2j", nil, true, append(options, "-dir", dir, "-name", "download.bin", "-size", strconv.Itoa(len(data)), "-sha256", digest, "-parts", parts, srv.URL+path)...)
			var job struct {
				State, SHA256 string
				Received      int64
				Parts         int
			}
			if json.Unmarshal(result, &job) != nil || job.State != "complete" || job.Received != int64(len(data)) || job.SHA256 != digest || strconv.Itoa(job.Parts) != parts || requests.Load()-before < int64(job.Parts) {
				t.Fatal("incomplete transfer")
			}
			file, err := os.ReadFile(filepath.Join(dir, "download.bin"))
			if err != nil || !bytes.Equal(file, data) {
				t.Fatal("wrong delivered file")
			}
		}
		dir := t.TempDir()
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if redirects.Load() == 0 {
			t.Fatal("redirect did not execute")
		}
		result := command(t, "jd2j", nil, false, append(options, "-dir", dir, "-name", "bad.bin", "-sha256", digest, srv.URL+"/corrupt")...)
		if _, err := os.Lstat(filepath.Join(dir, "bad.bin")); !os.IsNotExist(err) || !bytes.Contains(result, []byte(`"state":"failed"`)) || !bytes.Contains(result, []byte(`"error":"content verification failed"`)) {
			t.Fatal("digest rejection missing")
		}
		for _, name := range []string{"left", "right"} {
			command(t, "jd2j", nil, true, "add", "-dir", dir, "-sha256", digest, "-parts", "1", srv.URL+"/"+name)
		}
		options[0] = "run"
		command(t, "jd2j", nil, true, append(options, "-dir", dir, "-jobs", "2")...)
		if whole.Load() != 2 {
			t.Fatal("unexpected parallel GET count")
		}
		for _, name := range []string{"left", "right"} {
			file, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil || !bytes.Equal(file, data) {
				t.Fatal("parallel file differs")
			}
		}
	}
	t.Log("portable-transfer http=4/4 https=4/4 bytes=33554432 parts=1,4 parallel=2 untrusted=denied redirect=followed corrupt=rejected")
}

type object = map[string]any

func TestPortableInspection(t *testing.T) {
	const origin = "https://source.example"
	const target = "https://target.example"
	const link = target + "/a%2Fb"
	const in = origin + "/input"
	const base = "https://files.example/doc"
	const token = "test=demo"
	check := func(method string, steps ...object) object {
		if steps == nil {
			steps = []object{}
		}
		return object{"method": method, "url": in, "replay": object{"clock_ms": 1, "steps": steps}}
	}
	for _, rt := range []string{"dsl", "wasm"} {
		calls := 0
		run := func(c object, status, events string) object {
			t.Helper()
			raw := command(t, "pluginctl", c, true, "inspect", "-runtime", rt)
			var report object
			if json.Unmarshal(raw, &report) != nil {
				t.Fatal("invalid report")
			}
			result := report["result"].(object)
			actual, _ := json.Marshal(report["requests"])
			if report["transfer_allowed"] != false || report["replay"] != true || result["plan"] != nil || result["status"] != status || string(actual) != events {
				t.Fatalf("unexpected %s case %d: %s", rt, calls, raw)
			}
			calls++
			return report
		}
		for _, mode := range []string{"new", "previous", "missing"} {
			c := check("fetch_metadata")
			f := object{"base": base, "group": "folder", "object": "doc", "version": "v2", "name": "書類.bin", "size": 1024}
			c["file"], c["output_origin"] = f, target
			status, name, size := "ok", "書類.bin", float64(1024)
			if mode == "previous" {
				c["url"], c["output_origin"] = "http://source.example/input", "http://target.example"
				name, size = "saved.bin", 42
				f["previous_name"], f["previous_size"] = name, size
			}
			if mode == "missing" {
				f["object"] = ""
				status = "not-found"
			}
			r := run(c, status, "[]")
			result := r["result"].(object)
			md := result["metadata"].(object)
			if result["url"] != c["output_origin"].(string)+"/input" || r["exclusive"] != true || r["available"] != (status == "ok") || r["follow"] != (status == "ok") {
				t.Fatal("metadata flags")
			}
			if status == "ok" {
				if md["name"] != name || md["size"] != size || r["candidate"] != base+"/folder/doc/v2" {
					t.Fatal("incorrect metadata")
				}
			} else if len(md) != 0 || r["candidate"] != nil {
				t.Fatal("candidate for missing item")
			}
		}
		for _, code := range []int{302, 200, 404} {
			step := object{"url": in, "code": code, "set_cookie": token + "; Path=/"}
			status := "not-found"
			if code == 302 {
				step["location"], status = link, "ok"
			}
			c := check("crawl_links", step)
			c["output_origin"] = target
			r := run(c, status, `[["GET","/input",false]]`)
			links, _ := json.Marshal(r["result"].(object)["links"])
			if r["follow"] != false || r["cookie"] != true || code == 302 && string(links) != `["`+link+`"]` || code != 302 && string(links) != "null" {
				t.Fatal("wrong redirect or cookie")
			}
		}
		for _, code := range []int{200, 429} {
			c := check("check_availability", object{"url": in, "code": 302, "location": "/end", "set_cookie": token + "; Path=/"}, object{"url": origin + "/end", "code": code, "cookie": token})
			status := "ok"
			if code == 429 {
				status = "temporary"
			}
			r := run(c, status, `[["GET","/input",false],["GET","/end",true]]`)
			wait := r["result"].(object)["retry_after_ms"]
			if r["follow"] != true || r["cookie"] != true || r["available"] != (code == 200) || code == 429 && wait != float64(3600000) || code == 200 && wait != nil {
				t.Fatal("wrong retry or cookie")
			}
		}
		if calls != 8 {
			t.Fatal("case count")
		}
		for _, mismatch := range []string{"cookie", "requests"} {
			step := object{"url": in, "code": 200, "cookie": token}
			if mismatch == "requests" {
				step["url"] = origin + "/other"
			}
			reason := command(t, "pluginctl", check("check_availability", step), false, "inspect", "-runtime", rt)
			if string(bytes.TrimSpace(reason)) != "different_"+mismatch {
				t.Fatal("replay mismatch was not reported safely")
			}
		}
		const local = "http://127.0.0.1:1"
		ambiguous := object{"url": local + "/in", "method": "check_availability", "replay": nil}
		reason := command(t, "pluginctl", ambiguous, false, "inspect", "-runtime", rt, "-live", local)
		if string(bytes.TrimSpace(reason)) != "invalid" {
			t.Fatal("null replay was not rejected at input")
		}
		t.Logf("portable-inspect runtime=%s cases=%d/8 transfer=0 mismatch=2/2 null-replay=invalid", rt, calls)
	}
	for _, mode := range []string{"dsl", "wasm", "legacy"} {
		command(t, "pluginctl", object{"url": in, "method": "check_availability"}, false, "inspect", "-runtime", mode)
	}
}
