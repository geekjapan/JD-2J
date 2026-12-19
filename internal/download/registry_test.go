package download

import (
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

func TestActivationConflict(t *testing.T) {
	dir := private(t)
	ctx := t.Context()
	open := func() *Engine {
		e, err := Open(dir, Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { e.Close() })
		return e
	}
	a, b := open(), open()
	const slot = "fixture.dsl"
	for _, e := range []*Engine{a, b} {
		if i, err := e.Installed(ctx, slot); err != nil || i.Sequence != 0 {
			t.Fatal("initial state")
		}
	}
	allowed := func() error { return nil }
	good := Installed{Sequence: 2, Highest: 2, Signed: []byte("a")}
	if err := a.Activate(ctx, slot, 0, good, allowed); err != nil {
		t.Fatal(err)
	}
	next := Installed{Sequence: 3, Highest: 3, Signed: []byte("b")}
	if err := b.Activate(ctx, slot, 0, next, allowed); !errors.Is(err, ErrState) {
		t.Fatal("stale writer", err)
	}
	for _, lock := range []string{"writer", "reader"} {
		t.Run(lock, func(t *testing.T) {
			var release func() error
			if lock == "reader" {
				rows, err := a.db.QueryContext(ctx, "SELECT signed FROM installed")
				if err != nil {
					t.Fatal(err)
				}
				if !rows.Next() {
					t.Fatal("no installed plugin")
				}
				release = rows.Close
			} else {
				tx, err := a.db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				release = tx.Rollback
			}
			defer release()
			expired := errors.New("expired")
			var stale atomic.Bool
			done := make(chan error, 1)
			go func() {
				done <- b.Activate(ctx, slot, 2, next, func() error {
					if stale.Load() {
						return expired
					}
					return nil
				})
			}()
			deadline := time.Now().Add(3 * time.Second)
			for b.db.Stats().InUse == 0 {
				if time.Now().After(deadline) {
					t.Fatal("writer not waiting")
				}
				time.Sleep(time.Millisecond)
			}
			time.Sleep(25 * time.Millisecond)
			stale.Store(true)
			if err := release(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; !errors.Is(err, expired) {
				t.Fatal("expired while blocked", err)
			}

			if got, err := a.Installed(ctx, slot); err != nil || !reflect.DeepEqual(got, good) {
				t.Fatal("lost working package", err)
			}
		})
	}
	if _, err := b.db.Exec("CREATE TRIGGER full BEFORE UPDATE ON installed BEGIN SELECT RAISE(ABORT,'storage'); END"); err != nil {
		t.Fatal(err)
	}
	if err := b.Activate(ctx, slot, 2, next, allowed); !errors.Is(err, ErrDisk) {
		t.Fatal("failed activation", err)
	}
	if got, err := a.Installed(ctx, slot); err != nil || !reflect.DeepEqual(got, good) {
		t.Fatal("lost good update", err)
	}
}
