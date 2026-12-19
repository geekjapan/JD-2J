package download

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

func charge(origin string) Intent {
	x := intent(origin)
	x.Manifest.Permissions.Features = []string{"charge"}
	x.Manifest.Runtime = "legacy"
	x.Plan = nil
	x.Effect = &Effect{Kind: "charge", Job: "job1", Account: "account1", Target: origin + "/receipt", Currency: "JPY", AmountMinor: 100, ExpiresMS: time.Now().Add(time.Hour).UnixMilli()}
	return x
}

func acceptEffect(t *testing.T, e *Engine, x Intent) (string, string) {
	t.Helper()
	k := newTicket(t)
	if err := e.Reserve("alice", k, x); err != nil {
		t.Fatal(err)
	}
	r, err := e.Accept("alice", k, x)
	if err != nil || r.State != "accepted" {
		t.Fatal(err)
	}
	return k, r.ID
}

func TestEffectClaim(t *testing.T) {
	dir := private(t)
	var revoked atomic.Bool
	x := charge("https://effect.example")
	opt := Options{Authority: authority(x.Manifest, &revoked)}
	engines := []*Engine{}
	for range 4 {
		e, err := Open(dir, opt)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { e.Close() })
		engines = append(engines, e)
	}
	e := engines[0]
	k, id := acceptEffect(t, e, x)
	var count atomic.Int32
	send := func(ctx context.Context, op string, got Effect) error {
		if op != id || got != *x.Effect {
			t.Error("unbound intent")
		}
		count.Add(1)
		return nil
	}
	x.Effect.AmountMinor++
	if _, err := e.Accept("alice", k, x); err != api.Conflict {
		t.Fatal(err)
	}
	x.Effect.AmountMinor--
	if err := e.ExecuteEffect(t.Context(), "bob", id, send); err != api.UnknownOperation {
		t.Fatal(err)
	}
	revoked.Store(true)
	if err := e.ExecuteEffect(t.Context(), "alice", id, send); err != api.Denied {
		t.Fatal(err)
	}
	revoked.Store(false)
	if count.Load() != 0 {
		t.Fatal("premature send")
	}
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			err := engines[i%4].ExecuteEffect(t.Context(), "alice", id, send)
			if err != nil && err != api.Reconcile {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if err := e.ExecuteEffect(t.Context(), "alice", id, send); err != nil {
		t.Fatal(err)
	}
	r, err := e.Accept("alice", k, x)
	if err != nil || r.State != "completed" || r.Attempt != 1 || count.Load() != 1 {
		t.Fatal(r, count.Load(), err)
	}
	_, pending := acceptEffect(t, e, x)
	if err := e.ExecuteEffect(t.Context(), "alice", pending, func(context.Context, string, Effect) error { return context.DeadlineExceeded }); err != api.Reconcile {
		t.Fatal(err)
	}
	if err := e.ExecuteEffect(t.Context(), "alice", pending, send); err != api.Reconcile || count.Load() != 1 {
		t.Fatal(err)
	}
}

func TestEffectCrash(t *testing.T) {
	if phase := os.Getenv("JD2J_EFFECT_PHASE"); phase != "" {
		origin := os.Getenv("JD2J_TEST_ORIGIN")
		x := charge(origin)
		e, err := Open(os.Getenv("JD2J_TEST_DIR"), Options{Authority: authority(x.Manifest, new(atomic.Bool)), FixtureOrigin: origin})
		if err != nil {
			t.Fatal(err)
		}
		err = e.ExecuteEffect(t.Context(), "alice", os.Getenv("JD2J_EFFECT_ID"), func(ctx context.Context, id string, f Effect) error {
			if phase == "before" {
				os.Exit(76)
			}
			req, err := http.NewRequestWithContext(ctx, "POST", f.Target, nil)
			if err != nil {
				return err
			}
			req.Header.Set("X-Operation", id)
			resp, err := http.DefaultTransport.RoundTrip(req)
			if resp != nil {
				resp.Body.Close()
			}
			return err
		})
		t.Fatalf("fault not reached: %v", err)
	}
	for _, phase := range []string{"before", "after"} {
		t.Run(phase, func(t *testing.T) {
			var count atomic.Int32
			sent := make(chan string, 2)
			srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				count.Add(1)
				sent <- r.Header.Get("X-Operation")
				<-r.Context().Done()
			}))
			defer srv.Close()
			dir := private(t)
			x := charge(srv.URL)
			opt := Options{Authority: authority(x.Manifest, new(atomic.Bool))}
			e := openTest(t, dir, srv, opt)
			k, id := acceptEffect(t, e, x)
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestEffectCrash$")
			cmd.Env = append(os.Environ(), "JD2J_EFFECT_PHASE="+phase, "JD2J_TEST_ORIGIN="+srv.URL, "JD2J_TEST_DIR="+dir, "JD2J_EFFECT_ID="+id)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			want := int32(0)
			if phase == "after" {
				want = 1
				select {
				case op := <-sent:
					if op != id {
						t.Error("unexpected operation")
					}
					if err := cmd.Process.Kill(); err != nil {
						t.Error(err)
					}
				case <-ctx.Done():
					t.Error("missing external action")
				}
			}
			var ex *exec.ExitError
			if err := cmd.Wait(); !errors.As(err, &ex) || phase == "before" && ex.ExitCode() != 76 {
				t.Fatal(err)
			}
			e = openTest(t, dir, srv, opt)
			r, err := e.Accept("alice", k, x)
			if err != nil || r.ID != id || r.Attempt != 1 || r.State != "needs_reconciliation" {
				t.Fatal(r, err)
			}
			canary := func(context.Context, string, Effect) error { count.Add(1); return nil }
			if err := e.ExecuteEffect(t.Context(), "alice", id, canary); err != api.Reconcile {
				t.Fatal(err)
			}
			for _, backend := range []string{"dsl", "wasm"} {
				replacement := x
				replacement.Manifest.Runtime = backend
				other := openTest(t, dir, srv, Options{Authority: authority(replacement.Manifest, new(atomic.Bool))})
				if _, err := other.Accept("alice", k, replacement); err != api.Conflict {
					t.Fatal(backend, err)
				}
				if err := other.ExecuteEffect(t.Context(), "alice", id, canary); err != api.Denied || count.Load() != want {
					t.Fatal(backend, err, count.Load())
				}
			}
		})
	}
}
