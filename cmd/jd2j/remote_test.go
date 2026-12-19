package main

import (
	"context"
	"errors"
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

func TestIdleInputCancellation(t *testing.T) {
	var left atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/pair":
			io.WriteString(w, `{"token":"ABCDEFGHIJKLMNOPQRSTUVWXYZ","code":"ABCDEFGHIJ"}`)
		case "/v1/session":
			io.WriteString(w, `{"role":"operator"}`)
		case "/v1/leave":
			if r.Header.Get("Authorization") == "Bearer ABCDEFGHIJKLMNOPQRSTUVWXYZ" {
				left.Add(1)
			}
			io.WriteString(w, "{}")
		default:
			t.Error("unexpected operation")
		}
	}))
	defer s.Close()
	for _, mode := range []string{"batch", "remote"} {
		t.Run(mode, func(t *testing.T) {
			input, writer := io.Pipe()
			defer writer.Close()
			defer input.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				if mode == "remote" {
					done <- remote(ctx, s.URL, input, io.Discard)
				} else {
					done <- batches(ctx, nil, input, io.Discard, func() error { return nil })
				}
			}()
			// The partial line must reach the scanner, but stdin stays open.
			go func() {
				_, _ = io.WriteString(writer, "r")
				cancel()
			}()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) || mode == "remote" && left.Load() != 1 {
					t.Fatal("interrupted input did not unwind cleanly", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("still waiting for input")
			}
		})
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
