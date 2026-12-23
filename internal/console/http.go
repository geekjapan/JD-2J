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

	"github.com/geekjapan/JD-2J/internal/consolehttp"
	"github.com/geekjapan/JD-2J/internal/download"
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

// A rejection explains a status that has several causes. Clients that predate it read only the status.
type rejection string

func send(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	if status >= 400 {
		reply := map[string]any{"error": status}
		if reason, ok := data.(rejection); ok {
			reply["reason"] = reason
		}
		data = reply
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	consolehttp.Protect(h)
	if s.stopped() || r.Context().Err() != nil {
		send(w, http.StatusServiceUnavailable, nil)
		return
	}
	if !consolehttp.Valid(s.origin, r) {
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
	auth := r.Header.Values("Authorization")
	var key digest
	if len(auth) == 1 && strings.HasPrefix(auth[0], "Bearer ") {
		key = sha256.Sum256([]byte(auth[0][7:]))
	}
	busy := !s.admit(key, time.Now())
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
	if r.URL.Path == "/v1/pair" && r.Method == "POST" {
		if len(auth) != 0 || !decode(data, "", "", &struct{}{}) {
			send(w, 400, nil)
			return
		}
		s.mu.Lock()
		if s.stopped() || r.Context().Err() != nil {
			s.mu.Unlock()
			send(w, http.StatusServiceUnavailable, nil)
			return
		}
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
	if r.Method == "GET" && (r.URL.Path == "/v1/events" || r.URL.Path == "/v1/queue/events") {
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
	// Released clients follow /v1/events, which keeps sending every job and grows with the history.
	windowed := r.URL.Path == "/v1/queue/events"
	for {
		var q download.Queue
		var err error
		if windowed {
			q, err = s.queue()
		} else {
			q.Jobs, err = s.jobs()
		}
		s.mu.Lock()
		record, valid := s.active(key, time.Now())
		snapshot := s.display(s.role(record.actor))
		s.mu.Unlock()
		if err != nil || !valid || record.actor == "" {
			if last == nil {
				if err != nil {
					send(w, http.StatusServiceUnavailable, nil)
				} else {
					send(w, http.StatusUnauthorized, nil)
				}
			}
			return
		}
		snapshot["jobs"] = q.Jobs
		if windowed {
			snapshot["counts"], snapshot["older"] = q.Counts, q.Older
		}
		data, err := json.Marshal(snapshot)
		if err != nil {
			if last == nil {
				send(w, http.StatusInternalServerError, nil)
			}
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
