//go:build cgo

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/geekjapan/JD-2J/internal/console"
	"github.com/geekjapan/JD-2J/internal/consoleclient"
	"github.com/geekjapan/JD-2J/internal/download"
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

func TestNativeFailureText(t *testing.T) {
	general := failureText(download.Job{Failure: "transfer"})
	seen := map[string]string{general: "transfer"}
	for reason, word := range map[string]string{"collision": "別の名前", "integrity": "ハッシュ", "unavailable": "再試行 2 回"} {
		text := failureText(download.Job{Failure: reason, Retries: 2})
		if other, ok := seen[text]; ok || !strings.Contains(text, word) {
			t.Errorf("%s is explained like %s: %s", reason, other, text)
		}
		seen[text] = reason
	}
	// A failed job keeps its name, so adding it again before cancelling it ends in a collision.
	if text := failureText(download.Job{Failure: "integrity"}); !strings.Contains(text, "中止") {
		t.Errorf("integrity leaves out the cancel step: %s", text)
	} else if !strings.Contains(text, "変更") {
		t.Errorf("integrity blames only the expected values, which may not be given: %s", text)
	}
	// Reasons from a later daemon, and the single one an older daemon sends, keep the general advice.
	if failureText(download.Job{Failure: "later"}) != general || general == "" {
		t.Error("unknown reason not explained")
	}
}

func TestNativeConflictText(t *testing.T) {
	for reply, word := range map[string]string{`{"error":409,"reason":"collision"}`: "別の保存名", `{"error":409}`: "競合", `{"error":409,"reason":"later"}`: "競合"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/pair":
				io.WriteString(w, `{"code":"ABCDEFGHIJ","token":"ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"}`)
			case "/v1/leave":
				io.WriteString(w, "{}")
			default:
				w.WriteHeader(409)
				io.WriteString(w, reply)
			}
		}))
		requests, results := make(chan command), make(chan view)
		ctx, stop := context.WithCancel(t.Context())
		c := new(controller)
		go c.run(ctx, requests, results)
		requests <- command{id: connect, url: srv.URL}
		<-results
		c.role, c.plan = "operator", &console.PlanSummary{ID: "x"}
		requests <- command{id: confirm, plan: "x"}
		if v := <-results; !strings.Contains(v.message, word) || v.role != "operator" {
			t.Errorf("%s shown as %q, role %q", reply, v.message, v.role)
		}
		stop()
		for range results {
		}
		srv.Close()
	}
}

// A daemon without the bounded list sends every job. 37,500 of them pass the 8 MiB reply limit.
func TestNativeLongHistoryFromOldDaemon(t *testing.T) {
	count := 100
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/pair":
			io.WriteString(w, `{"code":"ABCDEFGHIJ","token":"ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"}`)
		case "/v1/leave":
			io.WriteString(w, "{}")
		case "/v1/session":
			io.WriteString(w, `{"role":"operator"}`)
		case "/v1/settings":
			io.WriteString(w, `{"settings":{"parts":4,"priority":0,"notify":true},"plugins":{}}`)
		case "/v1/jobs":
			fmt.Fprintf(w, `[{"id":"LIVE","name":"live.bin","state":"paused","priority":0,"parts":1,"total":-1,"received":0,"retries":0}`)
			for i := range count {
				fmt.Fprintf(w, `,{"id":"JOB%05d","name":"archive-%06d.part01.rar","state":"complete","priority":0,"parts":1,"total":5,"received":5,"sha256":"%064d","retries":0}`, i, i, 0)
			}
			io.WriteString(w, "]\n")
		default:
			w.WriteHeader(404)
			io.WriteString(w, `{"error":404}`)
		}
	}))
	defer srv.Close()
	var c controller
	if err := c.act(t.Context(), command{id: connect, url: srv.URL}); err != nil {
		t.Fatal(err)
	}
	defer c.leave()
	if err := c.act(t.Context(), command{id: idle}); err != nil || c.role != "operator" || strings.Contains(c.message, "更新") {
		t.Fatal("short history", err, c.message)
	}
	count = 45000
	if err := c.act(t.Context(), command{id: idle}); err != nil || c.role != "operator" {
		t.Fatal("window gave up on a long history", err)
	}
	if len(c.jobs) != 51 || c.jobs[0].ID != "LIVE" || c.jobs[1].ID != "JOB44999" || !strings.Contains(c.message, "デーモンを更新") {
		t.Fatal("unexpected window", len(c.jobs), c.message)
	}
	if c.title() != "未完了 1 件　完了 45000 件のうち新しい 50 件" || c.older != "" {
		t.Fatal("unexpected title or link to pages the old daemon lacks", c.title(), c.older)
	}
	c.message = ""
	if err := c.act(t.Context(), command{id: idle}); err != nil || c.message != "" {
		t.Fatal("the advice covers every later notice", err, c.message)
	}
	if err := c.act(t.Context(), command{id: refresh}); err != nil || !strings.Contains(c.message, "デーモンを更新") {
		t.Fatal("the advice is lost", err)
	}
}

func TestNativeOlderPages(t *testing.T) {
	window := `{"jobs":[{"id":"A","name":"a.bin","state":"queued"},{"id":"B","name":"b.bin","state":"complete"}],"counts":{"active":3,"complete":60,"cancelled":2},"older":"B"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, map[string]string{
			"/v1/pair": `{"code":"ABCDEFGHIJ","token":"ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"}`, "/v1/leave": "{}", "/v1/session": `{"role":"operator"}`,
			"/v1/settings": `{"settings":{"notify":true}}`, "/v1/queue": window, "/v1/control": "{}",
			"/v1/queue/older/B": `{"jobs":[{"id":"C","name":"c.bin","state":"cancelled"}],"older":""}`,
		}[r.URL.Path])
	}))
	defer srv.Close()
	var c controller
	act := func(a command, rows, title string) {
		t.Helper()
		if err := c.act(t.Context(), a); err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, j := range c.jobs {
			got += j.ID
		}
		if got != rows || c.title() != title {
			t.Fatal("unexpected rows", got, c.title())
		}
	}
	const newestTitle, olderTitle = "未完了 3 件のうち 1 件　完了 60・中止 2 件のうち新しい 1 件", "未完了 3 件　完了 60・中止 2 件のうち以前の 1 件"
	act(command{id: connect, url: srv.URL}, "", "")
	defer c.leave()
	act(command{id: idle}, "AB", newestTitle)
	act(command{id: older}, "C", olderTitle)
	if c.older != "" {
		t.Fatal("offered a page past the end")
	}
	// The page stays while the queue moves on behind it.
	window = `{"jobs":[{"id":"A","name":"a.bin","state":"complete"}],"counts":{"complete":61},"older":""}`
	act(command{id: idle}, "C", "未完了 0 件　完了 61 件のうち以前の 1 件")
	if c.message != "完了  a.bin" {
		t.Fatal("missed a completion while reading an older page", c.message)
	}
	act(command{id: newest}, "A", "未完了 0 件　完了 61 件のうち新しい 1 件")
	window = `{"jobs":[{"id":"B","name":"b.bin","state":"complete"}],"counts":{"complete":1},"older":"B"}`
	act(command{id: idle}, "B", "未完了 0 件　完了 1 件")
	act(command{id: older}, "C", "未完了 0 件　完了 1 件のうち以前の 1 件")
	act(command{id: pause, job: "A"}, "B", "未完了 0 件　完了 1 件")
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
