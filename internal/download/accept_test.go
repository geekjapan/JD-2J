package download

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/pkg/sdk"
	"github.com/geekjapan/JD-2J/plugins/examples"
)

func intent(origin string) Intent {
	m := examples.Hoster{Origin: origin}.Manifest()
	return Intent{Manifest: m, Plan: &api.Plan{API: api.Version, URL: origin + "/file/a", Method: "GET", Name: "item", Connections: 1, ExpiresMS: time.Now().Add(time.Hour).UnixMilli(), Retryable: true, Retries: 2}}
}

func authority(m api.Manifest, revoked *atomic.Bool) Authority {
	return func(principal string, intent Intent, _ Lookup) (api.Grant, error) {
		g := api.Grant{Pinned: m.Digest(), User: m.Permissions, System: m.Permissions, Limits: m.Limits}
		if principal != "alice" || intent.Manifest.ID != m.ID || revoked.Load() {
			return api.Grant{}, api.Denied
		}
		return g, nil
	}
}

func newTicket(t *testing.T) string {
	t.Helper()
	key, err := sdk.Begin(func(s string) error { return os.WriteFile(filepath.Join(t.TempDir(), "ticket"), []byte(s), 0600) })
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestLostReceipt(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) > 1 || r.Header.Get("Range") != "" {
			t.Error("unexpected request")
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	x := intent(srv.URL)
	dir := private(t)
	path := filepath.Join(dir, ".jd2j", "receipt")
	var revoked atomic.Bool
	opt := Options{Authority: authority(x.Manifest, &revoked)}
	first := openTest(t, dir, srv, opt)
	key, err := sdk.Begin(func(key string) error { return os.WriteFile(path, []byte(key), 0600) })
	if err != nil {
		t.Fatal(err)
	}
	if _, err = first.Accept("alice", key, x); !errors.Is(err, api.UnknownOperation) {
		t.Fatal(err)
	}
	if err = first.Reserve("alice", key, x); err != nil {
		t.Fatal(err)
	}
	if _, err = first.Accept("alice", key, x); err != nil {
		t.Fatal(err)
	}
	if err = first.Close(); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	workers := []*Engine{}
	for range 4 {
		workers = append(workers, openTest(t, dir, srv, opt))
	}
	var group sync.WaitGroup
	results := make(chan Receipt, 32)
	for i := range cap(results) {
		group.Go(func() {
			receipt, err := workers[i%len(workers)].Accept("alice", string(saved), x)
			if err != nil {
				t.Error(err)
				return
			}
			results <- receipt
		})
	}
	group.Wait()
	close(results)
	if len(results) != cap(results) {
		t.Fatal("missing receipt")
	}
	e := workers[0]
	items, err := e.List()
	if err != nil || len(items) != 1 || calls.Load() != 0 {
		t.Fatal(items, err)
	}
	for r := range results {
		if r.ID != items[0].ID || r.State != "accepted" || r.Attempt != 0 {
			t.Fatal(r)
		}
	}
	if err = e.Reserve("alice", key, x); err != nil {
		t.Fatal(err)
	}
	wrong := x
	other := *x.Plan
	other.Name = "second"
	wrong.Plan = &other
	if err = e.Reserve("alice", key, wrong); !errors.Is(err, api.Conflict) {
		t.Fatal(err)
	}
	if _, err = e.Accept("alice", key, wrong); !errors.Is(err, api.Conflict) {
		t.Fatal(err)
	}
	if _, err = e.Accept("bob", key, x); !errors.Is(err, api.Denied) {
		t.Fatal(err)
	}
	if err = e.Run(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	assertFile(t, dir, "item", []byte("ok"))
	again, err := e.Accept("alice", key, x)
	if err != nil || again.ID != items[0].ID || calls.Load() != 1 {
		t.Fatal(again, err)
	}
	revoked.Store(true)
	if _, err = e.Accept("alice", key, x); !errors.Is(err, api.Denied) {
		t.Fatal(err)
	}
}

func TestPlanStorageError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	e := openTest(t, private(t), srv, Options{})
	tr := transfer{Engine: e, job: Job{ID: "absent"}}
	if _, err := tr.authorize(); !errors.Is(err, api.Denied) {
		t.Fatal(err)
	}
	if _, err := e.db.Exec("ALTER TABLE operations RENAME TO unavailable"); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.authorize(); !errors.Is(err, ErrDisk) {
		t.Fatal(err)
	}
}

func TestPlanReauthorization(t *testing.T) {
	for _, phase := range []string{"restart", "redirect", "retry", "revoked", "query-redirect"} {
		t.Run(phase, func(t *testing.T) {
			var revoked atomic.Bool
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) > 1 {
					t.Error("revoked authority reused")
				}
				if phase == "query-redirect" {
					http.Redirect(w, r, "/file/b?unsafe=1", 302)
					return
				}
				revoked.Store(true)
				if phase == "retry" {
					w.WriteHeader(503)
					return
				}
				http.Redirect(w, r, "/file/b", 302)
			}))
			defer srv.Close()
			dir := private(t)
			x := intent(srv.URL)
			opt := Options{Retries: 3, Authority: authority(x.Manifest, &revoked)}
			e := openTest(t, dir, srv, opt)
			key := newTicket(t)
			if err := e.Reserve("alice", key, x); err != nil {
				t.Fatal(err)
			}
			r, err := e.Accept("alice", key, x)
			if err != nil {
				t.Fatal(err)
			}
			if phase == "restart" {
				e.Close()
				e = openTest(t, dir, srv, Options{})
			}
			if phase == "revoked" {
				revoked.Store(true)
			}
			if err = e.Run(t.Context(), r.ID); err == nil {
				t.Fatal("revocation ignored")
			}
			want := int32(1)
			if phase == "restart" || phase == "revoked" {
				want = 0
			}
			if calls.Load() != want {
				t.Fatal(calls.Load())
			}
			state(t, e, r.ID, "failed")
			absent(t, filepath.Join(dir, x.Plan.Name))
		})
	}
}

func TestConsolePlanRollbackAndExpiry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }))
	defer srv.Close()
	x := intent(srv.URL)
	dir := private(t)
	opt := Options{Authority: authority(x.Manifest, &atomic.Bool{})}
	e := openTest(t, dir, srv, opt)
	original, err := e.AddPlan("alice", x, 3, 0)
	if err != nil || original.Priority != 3 {
		t.Fatal("console plan", err)
	}
	for range 3 {
		if _, err = e.AddPlan("alice", x, 0, 0); !errors.Is(err, ErrCollision) {
			t.Fatal("duplicate plan", err)
		}
	}
	if _, err = e.Control(original.ID, "pause"); err != nil {
		t.Fatal(err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e = openTest(t, dir, srv, opt)
	for _, table := range []string{"operations", "jobs"} {
		var rows int
		if err = e.db.QueryRow("SELECT count(*) FROM " + table).Scan(&rows); err != nil || rows != 1 {
			t.Fatal("orphan", table, rows, err)
		}
	}
	if _, err = e.db.Exec("UPDATE operations SET intent=cast(json_set(cast(intent as text),'$.plan.expires_ms',1) as blob) WHERE id=?", original.ID); err != nil {
		t.Fatal(err)
	}
	j, err := e.Get(original.ID)
	if err != nil || j.State != "paused" || j.Failure != "expired" {
		t.Fatal("expired plan not visible", err)
	}
	if _, err = e.Control(original.ID, "resume"); !errors.Is(err, ErrState) {
		t.Fatal("requeued expired plan", err)
	}
	state(t, e, original.ID, "paused")
	if _, err = e.Control(original.ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	if _, err = e.AddPlan("alice", x, 3, 0); err != nil {
		t.Fatal("could not register a new plan", err)
	}
}

func TestReceiptRollback(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	x := intent(srv.URL)
	e := openTest(t, private(t), srv, Options{Authority: authority(x.Manifest, &atomic.Bool{})})
	other := add(t, e, Spec{URL: srv.URL, Name: x.Plan.Name})
	key := newTicket(t)
	if err := e.Reserve("alice", key, x); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Accept("alice", key, x); !errors.Is(err, ErrCollision) {
		t.Fatal(err)
	}
	if _, err := e.Control(other.ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	a, err := e.Accept("alice", key, x)
	if err != nil {
		t.Fatal(err)
	}
	state(t, e, a.ID, "queued")
}

func TestUpgradeV1(t *testing.T) {
	dir := private(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("v1")) }))
	defer srv.Close()
	old := openTest(t, dir, srv, Options{})
	j := add(t, old, Spec{URL: srv.URL, Name: "v1"})
	if _, err := old.db.Exec("DROP TABLE operations;PRAGMA user_version=1"); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	e := openTest(t, dir, srv, Options{})
	if err := e.Run(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	assertFile(t, dir, j.Name, []byte("v1"))
	var n int
	if err := e.db.QueryRow("SELECT count(*) FROM operations").Scan(&n); err != nil || n != 0 {
		t.Fatal(err)
	}
}

func TestApprovalExpiresBehindReader(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	dir := private(t)
	x := intent(srv.URL)
	reader := openTest(t, dir, srv, Options{})
	started := make(chan struct{})
	notify := sync.OnceFunc(func() { close(started) })
	base := authority(x.Manifest, new(atomic.Bool))
	e := openTest(t, dir, srv, Options{Authority: func(principal string, x Intent, current Lookup) (api.Grant, error) {
		notify()
		return base(principal, x, current)
	}})
	if _, err := reader.db.Exec("BEGIN"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := reader.db.QueryRow("SELECT COUNT(*) FROM jobs").Scan(&count); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	approveBy := time.Now().Add(250 * time.Millisecond)
	go func() {
		_, err := e.AddPlan("alice", x, 0, approveBy.UnixMilli())
		result <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("admission not reached")
	}
	<-time.After(time.Until(approveBy))
	if _, err := reader.db.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, api.Expired) {
		t.Fatal("late registration", err)
	}
	if _, err := e.AddConfirmed(specFor(x.Plan), approveBy.UnixMilli()); !errors.Is(err, api.Expired) {
		t.Fatal("late direct registration", err)
	}
	if err := e.db.QueryRow("SELECT (SELECT COUNT(*) FROM jobs)+(SELECT COUNT(*) FROM operations)").Scan(&count); err != nil || count != 0 {
		t.Fatal("stale reservation")
	}
}
