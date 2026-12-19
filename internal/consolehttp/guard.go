package consolehttp

import (
	"net/http"
	"strings"
)

func Protect(h http.Header) {
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; connect-src 'self'; img-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("X-Frame-Options", "DENY")
}

func only(h http.Header, key, want string) bool {
	values := h.Values(key)
	return len(values) == 1 && values[0] == want
}

func Valid(origin string, r *http.Request) bool {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if scheme+"://"+r.Host != origin || r.RequestURI != r.URL.Path || r.URL.IsAbs() || r.URL.RawQuery != "" {
		return false
	}
	h := r.Header
	if len(h.Values("Origin")) != 0 && !only(h, "Origin", origin) {
		return false
	}
	for key := range h {
		if key == "Forwarded" || strings.HasPrefix(key, "X-Forwarded-") || key == "Proxy-Authorization" {
			return false
		}
	}
	if r.Method == "GET" {
		return r.ContentLength == 0 && len(r.TransferEncoding) == 0
	}
	return r.Method == "POST" && only(h, "Origin", origin) && only(h, "X-JD2J", "1") &&
		only(h, "Content-Type", "application/json") && len(h.Values("Content-Encoding")) == 0
}
