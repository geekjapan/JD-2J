package main

import (
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/geekjapan/JD-2J/internal/consolehttp"
)

// Pin the page to bundled assets. The selected port can return data, never navigation or scripts.
func window(origin string, target *url.URL, files http.Handler) http.Handler {
	proxy := &httputil.ReverseProxy{
		ErrorLog:  log.New(io.Discard, "", 0),
		Transport: &http.Transport{DisableCompression: true, ResponseHeaderTimeout: 10 * time.Second, IdleConnTimeout: 15 * time.Second, MaxResponseHeaderBytes: 16384},
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Scheme = target.Scheme
			p.Out.URL.Host = target.Host
			p.Out.Host = target.Host
			p.Out.Header = make(http.Header)
			for _, k := range []string{"Authorization", "Content-Type", "X-JD2J"} {
				for _, v := range p.In.Header.Values(k) {
					p.Out.Header.Add(k, v)
				}
			}
			p.Out.Header.Set("Origin", target.Scheme+"://"+target.Host)
		},
		ModifyResponse: func(r *http.Response) error {
			kind := r.Header.Get("Content-Type")
			path := r.Request.URL.Path
			events := (path == "/v1/events" || path == "/v1/queue/events") && r.StatusCode == 200 && kind == "text/event-stream"
			if r.StatusCode < 200 || (r.StatusCode >= 300 && r.StatusCode < 400) || (kind != "application/json" && !events) || len(r.Trailer) > 0 {
				return errors.New("unexpected response")
			}
			r.Header = http.Header{"Content-Type": []string{kind}}
			return nil
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		consolehttp.Protect(w.Header())
		if !consolehttp.Valid(origin, r) || len(r.Header.Values("Upgrade")) != 0 {
			w.WriteHeader(403)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			if len(r.Header.Values("Cookie")) != 0 {
				w.WriteHeader(403)
				return
			}
			proxy.ServeHTTP(w, r)
			return
		}
		if r.Method != "GET" && !(r.Method == "POST" && r.URL.Path == "/connected") {
			w.WriteHeader(404)
			return
		}
		files.ServeHTTP(w, r)
	})
}
