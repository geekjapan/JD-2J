package console

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

func Origin(addr string, tls bool) (string, error) {
	p, err := netip.ParseAddrPort(addr)
	if err != nil || p.Addr().Zone() != "" || p.Addr().Is4In6() || p.Addr().IsUnspecified() || p.Addr().IsMulticast() ||
		!tls && !p.Addr().IsLoopback() {
		return "", errConfig
	}
	scheme := "http"
	if tls {
		scheme = "https"
	}
	host := p.String()
	if tls && p.Port() == 443 || !tls && p.Port() == 80 {
		host = strings.TrimSuffix(host, fmt.Sprintf(":%d", p.Port()))
	}
	return scheme + "://" + host, nil
}

func Endpoint(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Host == "" {
		return nil, errConfig
	}
	addr := u.Host
	if u.Port() == "" {
		if u.Scheme == "https" {
			addr += ":443"
		} else {
			addr += ":80"
		}
	}
	origin, err := Origin(addr, u.Scheme == "https")
	if err != nil || origin != raw || u.Port() == "0" {
		return nil, errConfig
	}
	return u, nil
}

func send(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	if status >= 400 {
		data = map[string]int{"error": status}
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func only(h http.Header, key, want string) bool {
	values := h.Values(key)
	return len(values) == 1 && values[0] == want
}

func (s *Server) check(r *http.Request) bool {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if scheme+"://"+r.Host != s.origin || r.RequestURI != r.URL.Path || r.URL.IsAbs() || r.URL.RawQuery != "" {
		return false
	}
	h := r.Header
	if len(h.Values("Origin")) != 0 && !only(h, "Origin", s.origin) {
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
	return r.Method == "POST" && only(h, "Origin", s.origin) && only(h, "X-JD2J", "1") &&
		only(h, "Content-Type", "application/json") && len(h.Values("Content-Encoding")) == 0
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; connect-src 'self'; img-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("X-Frame-Options", "DENY")
	if !s.check(r) {
		send(w, 403, nil)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/v1/") {
		if r.Method == "GET" && s.assets != nil {
			s.assets.ServeHTTP(w, r)
		} else {
			send(w, 404, nil)
		}
		return
	}
	if len(r.Header.Values("Cookie")) != 0 {
		send(w, 403, nil)
		return
	}
	now := time.Now()
	s.mu.Lock()
	if now.Sub(s.window) >= time.Second {
		s.window, s.count = now, 0
	}
	s.count++
	busy := s.count > 120
	s.mu.Unlock()
	if busy {
		h.Set("Retry-After", "1")
		send(w, 429, nil)
		return
	}
	var data []byte
	if r.Method == "POST" {
		var err error
		data, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
		if err != nil {
			send(w, 413, nil)
			return
		}
	}
	auth := r.Header.Values("Authorization")
	if r.URL.Path == "/v1/pair" && r.Method == "POST" {
		if len(auth) != 0 || !decode(data, "", "", &struct{}{}) {
			send(w, 400, nil)
			return
		}
		s.mu.Lock()
		p, ok := s.pair(time.Now())
		s.mu.Unlock()
		if !ok {
			send(w, 429, nil)
			return
		}
		send(w, 201, p)
		return
	}
	if len(auth) != 1 || !strings.HasPrefix(auth[0], "Bearer ") {
		send(w, 401, nil)
		return
	}
	key := sha256.Sum256([]byte(auth[0][7:]))
	if r.Method == "GET" && r.URL.Path == "/v1/events" {
		s.events(w, r, key)
		return
	}
	status, result := s.dispatch(r, key, data)
	send(w, status, result)
}

func (s *Server) events(w http.ResponseWriter, r *http.Request, key digest) {
	s.mu.Lock()
	user, ok := s.active(key, time.Now())
	s.mu.Unlock()
	if !ok || user.actor == "" {
		send(w, 401, nil)
		return
	}
	select {
	case s.streams <- struct{}{}:
		defer func() { <-s.streams }()
	default:
		send(w, 429, nil)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	controller := http.NewResponseController(w)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	var last []byte
	var sent time.Time
	for {
		jobs, err := s.jobs()
		s.mu.Lock()
		record, valid := s.active(key, time.Now())
		prefs, plugins := s.Settings, s.Plugins
		s.mu.Unlock()
		if err != nil || !valid || record.actor == "" {
			return
		}
		data, err := json.Marshal(map[string]any{"jobs": jobs, "settings": prefs, "plugins": plugins})
		if err != nil {
			return
		}
		if !bytes.Equal(data, last) || time.Since(sent) >= 5*time.Second {
			if controller.SetWriteDeadline(time.Now().Add(10*time.Second)) != nil {
				return
			}
			if _, err = fmt.Fprintf(w, "data: %s\n\n", data); err != nil || controller.Flush() != nil {
				return
			}
			last, sent = data, time.Now()
		}
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
	}
}
