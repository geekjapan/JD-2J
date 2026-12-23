//go:build cgo

package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/geekjapan/JD-2J/internal/console"
	"github.com/geekjapan/JD-2J/internal/consoleclient"
)

func TestNativePlanBoundary(t *testing.T) {
	const origin = "https://fixture.invalid"
	const id = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	const plugin = "test-link.dsl"
	no := false
	valid := console.PlanSummary{ID: id, Origin: origin, Name: "check.bin", Plugin: plugin, Parts: 1, Sequence: "1", Method: "GET", Resume: &no, Expires: time.Now().Add(time.Minute).UnixMilli()}
	for _, mutation := range []string{"ok", "reflected", "origin", "revoked", "resume", "sequence", "priority", "name", "expired"} {
		t.Run(mutation, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/pair":
					io.WriteString(w, `{"code":"ABCDEFGHIJ","token":"ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"}`)
				case "/v1/leave":
					io.WriteString(w, "{}")
				case "/v1/plan":
					p := valid
					switch mutation {
					case "reflected":
						p.ID = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
					case "origin":
						p.Origin += "/hidden"
					case "revoked":
						p.Plugin = ""
					case "resume":
						yes := true
						p.Resume = &yes
					case "sequence":
						p.Sequence = ""
					case "priority":
						p.Priority = -11
					case "name":
						p.Name = "../other"
					case "expired":
						p.Expires = 0
					}
					json.NewEncoder(w).Encode(p)
				default:
					t.Error("unexpected request")
				}
			}))
			defer srv.Close()
			var c controller
			ctx := t.Context()
			if err := c.act(ctx, command{id: connect, url: srv.URL}); err != nil {
				t.Fatal(err)
			}
			defer c.leave()
			c.role = "operator"
			c.prefs.Crawlers = map[string]string{plugin: origin}
			err := c.act(ctx, command{id: propose, plugin: plugin, url: origin + "/hidden?private=1"})
			if mutation != "ok" {
				if !errors.Is(err, consoleclient.ErrRemote) || c.plan != nil {
					t.Fatal("invalid plan displayed")
				}
				return
			}
			if err != nil || c.plan == nil {
				t.Fatal("valid plan not received")
			}
			text := summary(c.plan)
			if strings.Contains(text, "hidden") || strings.Contains(text, id) || !strings.Contains(text, "配布 1") {
				t.Fatal("unexpected presentation")
			}
			if err = c.act(ctx, command{id: confirm, plan: "different"}); err != consoleclient.HTTPError(409) {
				t.Fatal("confirmed a different plan")
			}
			c.role = "reader"
			if err = c.act(ctx, command{id: confirm, plan: id}); err != consoleclient.HTTPError(403) {
				t.Fatal("reader approved a transfer")
			}
		})
	}
}

func TestNativeLeaveNotice(t *testing.T) {
	for _, reply := range []int{200, 500} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/pair" {
				io.WriteString(w, `{"code":"ABCDEFGHIJ","token":"ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"}`)
				return
			}
			w.WriteHeader(reply)
			io.WriteString(w, "{}")
		}))
		for _, role := range []string{"", "reader"} {
			var c controller
			if err := c.act(t.Context(), command{id: connect, url: srv.URL}); err != nil {
				t.Fatal(err)
			}
			if role != "" {
				c.role, c.code = role, ""
			}
			c.act(t.Context(), command{id: connect, leaving: true})
			if strings.Contains(c.message, "切断") != (role != "") || strings.Contains(c.message, "revoke ABCDEFGHIJ") != (reply != 200) {
				t.Errorf("role %q, reply %d: %s", role, reply, c.message)
			}
		}
		srv.Close()
	}
}

func TestNativeStaleDisconnect(t *testing.T) {
	c := new(controller)
	if c.act(t.Context(), command{id: connect, leaving: true}) != nil || c.client != nil || c.code != "" {
		t.Fatal("re-paired after session expiry")
	}
}

func TestNativeAddress(t *testing.T) {
	for _, raw := range []string{"http://127.0.0.1", "http://127.0.0.1:8765"} {
		if !local(raw) {
			t.Error("refused daemon origin")
		}
	}
	for _, raw := range []string{"http://127.0.0.1:0", "http://127.0.0.1:80", "https://127.0.0.1", "http://127.0.0.1:1234/", "http://test@127.0.0.1", "http://example.org"} {
		if local(raw) {
			t.Error("accepted invalid daemon origin")
		}
	}
}
