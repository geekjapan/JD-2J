package download

import (
	"errors"
	"reflect"
	"testing"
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
	good := Installed{Sequence: 2, Highest: 2, Signed: []byte("a")}
	if err := a.Activate(ctx, slot, 0, good); err != nil {
		t.Fatal(err)
	}
	next := Installed{Sequence: 3, Highest: 3, Signed: []byte("b")}
	if err := b.Activate(ctx, slot, 0, next); !errors.Is(err, ErrState) {
		t.Fatal("stale writer", err)
	}
	if _, err := b.db.Exec("CREATE TRIGGER full BEFORE UPDATE ON installed BEGIN SELECT RAISE(ABORT,'storage'); END"); err != nil {
		t.Fatal(err)
	}
	if err := b.Activate(ctx, slot, 2, next); !errors.Is(err, ErrDisk) {
		t.Fatal("failed activation", err)
	}
	if got, err := a.Installed(ctx, slot); err != nil || !reflect.DeepEqual(got, good) {
		t.Fatal("lost good update", err)
	}
}
