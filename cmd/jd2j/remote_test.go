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

// The whole list outgrows the 8 MiB limit on a single reply. It must still arrive complete and unchanged.
func TestRemoteLongList(t *testing.T) {
	var list strings.Builder
	list.WriteByte('[')
	for i := range 45000 {
		if i > 0 {
			list.WriteByte(',')
		}
		fmt.Fprintf(&list, `{"id":"JOB%05d","name":"archive-%06d.part01.rar","state":"complete","priority":0,"parts":1,"total":5,"received":5,"sha256":"%064d","retries":0}`, i, i, 0)
	}
	list.WriteString("]\n")
	body := list.String()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/pair":
			io.WriteString(w, `{"token":"ABCDEFGHIJKLMNOPQRSTUVWXYZ","code":"ABCDEFGHIJ"}`)
		case "/v1/session":
			io.WriteString(w, `{"role":"operator"}`)
		case "/v1/jobs":
			io.WriteString(w, body)
		case "/v1/leave", "/v1/settings":
			io.WriteString(w, "{}")
		default:
			w.WriteHeader(404)
			io.WriteString(w, `{"error":404}`)
		}
	}))
	defer s.Close()
	var output strings.Builder
	if err := remote(t.Context(), s.URL, strings.NewReader("list\nsettings\nquit\n"), &output); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(output.String(), "\n"+body+"{}") {
		t.Fatal("list changed on its way", output.Len(), len(body))
	}
}

func TestRemoteConflict(t *testing.T) {
	for reply, want := range map[string]string{
		`{"error":409,"reason":"collision"}`: "another name",
		`{"error":409}`:                      "HTTP 409",
		`{"error":409,"reason":"later"}`:     "HTTP 409",
		"not json":                           "HTTP 409",
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/pair":
				io.WriteString(w, `{"token":"ABCDEFGHIJKLMNOPQRSTUVWXYZ","code":"ABCDEFGHIJ"}`)
			case "/v1/session":
				io.WriteString(w, `{"role":"operator"}`)
			case "/v1/leave":
				io.WriteString(w, "{}")
			default:
				w.WriteHeader(409)
				io.WriteString(w, reply)
			}
		}))
		err := remote(t.Context(), s.URL, strings.NewReader("add {}\n"), io.Discard)
		s.Close()
		if err == nil || !strings.Contains(err.Error(), want) || want == "HTTP 409" && strings.Contains(err.Error(), "name") {
			t.Errorf("%s explained as %v", reply, err)
		}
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
