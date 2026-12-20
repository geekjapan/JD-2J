package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/geekjapan/JD-2J/frontend/web"
)

func TestConnectRequiresOptIn(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		var out bytes.Buffer
		path, server := startPage(web.Handler(), enabled, &out)
		if (path == "/connect") != enabled {
			t.Fatal("unexpected start page")
		}
		for _, route := range []string{"/", "/connect", "/app.js"} {
			req := httptest.NewRequest("GET", route, nil)
			rec := httptest.NewRecorder()
			server.ServeHTTP(rec, req)
			expected := http.StatusOK
			if route == "/connect" && !enabled {
				expected = http.StatusNotFound
			}
			if rec.Code != expected || req.URL.Path != route {
				t.Fatal("unexpected route", enabled, route, rec.Code)
			}
		}
	}
}

func TestReadyOnceOnLocalWindow(t *testing.T) {
	const origin = "http://127.0.0.1:59120"
	for _, enabled := range []bool{false, true} {
		var out bytes.Buffer
		_, files := startPage(web.Handler(), enabled, &out)
		handler := window(origin, nil, files)
		for _, from := range []string{"http://foreign.invalid", origin, origin} {
			req := httptest.NewRequest("POST", "/connected", nil)
			req.Host = "127.0.0.1:59120"
			req.Header.Set("Origin", from)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-JD2J", "1")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			allowed := from == origin && enabled
			if (rec.Code == 204) != allowed || allowed && out.String() != "connected\n" || !allowed && out.Len() != 0 {
				t.Fatal("unexpected readiness", enabled, from, rec.Code)
			}
		}
	}
}

func TestLocalWindow(t *testing.T) {
	for _, raw := range []string{"http://127.0.0.1", "http://[::1]/", "http://127.0.0.1:5000", "http://[::1]:8080/"} {
		if _, err := endpoint(raw); err != nil {
			t.Error(raw)
		}
	}
	for _, raw := range []string{"http://localhost:42", "http://other.invalid:42", "http://127.0.0.1:0", "http://127.0.0.1:001", "http://127.0.0.1:4/v1/jobs", "http://127.0.0.1:4?a", "http://user@127.0.0.1:8", "file:///tmp/x", "javascript:1"} {
		if _, err := endpoint(raw); err == nil {
			t.Error(raw)
		}
	}
}
