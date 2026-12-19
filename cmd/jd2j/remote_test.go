package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRemoteIsolation(t *testing.T) {
	var seen atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { seen.Add(1) }))
	defer other.Close()
	const token = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	for _, mode := range []string{"redirect", "malformed", "reflected", "broken-stream", "denied", "bad-role", "logout", "revoked"} {
		t.Run(mode, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Origin") != "http://"+r.Host || r.Method == "POST" && r.Header.Get("X-JD2J") != "1" {
					t.Error("missing origin or CSRF proof")
				}
				if r.URL.Path == "/v1/pair" {
					if mode == "malformed" {
						io.WriteString(w, `{"token":"x","code":"bad"}`)
						return
					}
					fmt.Fprintf(w, `{"token":"%s","code":"ABCDEFGHIJ"}`, token)
					return
				}
				if r.Header.Get("Authorization") != "Bearer "+token {
					t.Error("missing authentication")
				}
				switch r.URL.Path {
				case "/v1/session":
					if mode == "bad-role" {
						io.WriteString(w, `{"role":"root"}`)
						return
					}
					io.WriteString(w, `{"role":"operator"}`)
				case "/v1/leave":
					if mode == "revoked" {
						http.Error(w, token, 401)
						return
					}
					if mode == "logout" {
						http.Error(w, token, 429)
						return
					}
					io.WriteString(w, "{}")
				case "/v1/events":
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, "data: invalid\n\n")
				default:
					switch mode {
					case "redirect":
						http.Redirect(w, r, other.URL, 307)
					case "denied":
						http.Error(w, token, 403)
					default:
						fmt.Fprintf(w, `{"error":"%s"}`, token)
					}
				}
			}))
			defer s.Close()
			cmd := "list\n"
			if mode == "broken-stream" {
				cmd = "next\n"
			}
			if mode == "logout" || mode == "revoked" {
				cmd = "quit\n"
			}
			var output strings.Builder
			err := remote(t.Context(), s.URL, strings.NewReader(cmd), &output)
			if (err == nil) != (mode == "revoked") || strings.Contains(fmt.Sprint(err)+output.String(), token) {
				t.Fatal("unsafe response")
			}
		})
	}
	if seen.Load() != 0 {
		t.Fatal("followed redirect")
	}
}

func TestEventCancellation(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer s.Close()
	p := peer{client: s.Client(), origin: s.URL, token: "TEST"}
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	if err := p.events(ctx, io.Discard, true); err == nil {
		t.Fatal("reported success with no snapshot")
	}
}
