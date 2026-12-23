package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func TestWindowBoundary(t *testing.T) {
	var calls atomic.Int32
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("followed navigation") }))
	defer redirect.Close()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Origin") != "http://"+r.Host {
			t.Error("upstream origin")
		}
		switch r.URL.Path {
		case "/v1/jobs":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Refresh", "0; url="+redirect.URL)
			w.Header().Set("Set-Cookie", "untrusted=true")
			io.WriteString(w, "[]")
		case "/v1/events", "/v1/queue/events", "/v1/queue":
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {}\n\n")
		case "/v1/settings":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<script>untrusted()</script>")
		default:
			http.Redirect(w, r, redirect.URL, 302)
		}
	}))
	defer bad.Close()
	target, _ := url.Parse(bad.URL)
	ts := httptest.NewUnstartedServer(nil)
	ts.Config.Handler = window("http://"+ts.Listener.Addr().String(), target, assets())
	ts.Start()
	defer ts.Close()
	for _, item := range []struct {
		path   string
		status int
	}{{"/", 200}, {"/app.js", 200}, {"/v1/session", 502}, {"/v1/settings", 502}, {"/v1/jobs", 200}, {"/v1/events", 200}, {"/v1/queue/events", 200}, {"/v1/queue", 502}, {"/v1/jobs?url=other", 403}} {
		res, err := ts.Client().Get(ts.URL + item.path)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != item.status || res.Header.Get("Refresh") != "" || res.Header.Get("Set-Cookie") != "" || strings.Contains(string(body), "untrusted()") {
			t.Fatal("unsafe response", item.path, res.StatusCode)
		}
	}
	if calls.Load() != 6 {
		t.Fatal("requested external page or script")
	}
}
