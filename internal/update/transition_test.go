package update_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"testing"

	"github.com/geekjapan/JD-2J/internal/download"
	"github.com/geekjapan/JD-2J/internal/update"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/tests/linkfixture"
)

func TestReleaseTrust(t *testing.T) {
	for _, rt := range []string{"dsl", "wasm"} {
		t.Run(rt, func(t *testing.T) { transition(t, rt) })
	}
}

func transition(t *testing.T, rt string) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	open := func() *download.Engine {
		db, err := download.Open(dir, download.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	db := open()
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	key := func() (update.Policy, ed25519.PrivateKey) {
		pub, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return update.Policy{Key: pub, Plugin: "test-link", Runtime: rt, Origin: "https://fixture.invalid"}, private
	}
	a, first := key()
	b, second := key()
	c, third := key()
	sign := func(k ed25519.PrivateKey, seq, version, rollback int) []byte {
		t.Helper()
		data, err := linkfixture.Sign(a, k, seq, version, rollback, 120)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	active := func(p update.Policy, raw []byte, highest int) {
		t.Helper()
		state, err := db.Installed(ctx, p.Slot())
		if err != nil || state.Highest != highest || !bytes.Equal(state.Signed, raw) {
			t.Fatal("working version was not retained", err)
		}
		if _, _, err = p.Current(state); err != nil {
			t.Fatal(err)
		}
	}
	install := func(p update.Policy, raw, expected []byte, old ed25519.PublicKey, ok bool) {
		t.Helper()
		trust := update.ReleaseTrust{PreviousKey: old}
		if expected != nil {
			trust.SHA256 = api.Sum(expected)
		}
		if err := p.Install(ctx, db, raw, trust); (err == nil) != ok {
			t.Fatalf("install expected %v, got %v", ok, err)
		}
	}
	one := sign(first, 1, 1, 0)
	two := sign(first, 2, 2, 0)
	install(a, one, nil, nil, false)
	install(a, one, two, nil, false)
	install(a, two, two, b.Key, false)
	install(a, two, two, nil, true)
	if a.RejectRevision(ctx, db, 2) == nil || b.RejectRevision(ctx, db, 4) == nil || a.RejectRevision(ctx, db, 4) != nil || a.RejectRevision(ctx, db, 4) != nil {
		t.Fatal("revision decision")
	}
	next := sign(second, 3, 3, 0)
	install(b, next, nil, a.Key, false)
	install(b, next, next, nil, false)
	install(b, next, next, c.Key, false)
	install(b, next, next, b.Key, false)
	install(b, next, two, a.Key, false)
	bad := append([]byte(nil), next...)
	bad[0] ^= 1
	install(b, bad, bad, a.Key, false)
	active(a, two, 2)
	install(b, next, next, a.Key, true)
	active(b, next, 3)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = open()
	if _, err := a.Crawl(ctx, db, a.Origin+"/item/a"); err == nil {
		t.Fatal("old key still active")
	}
	reverse := sign(first, 4, 5, 0)
	install(a, reverse, reverse, nil, false)
	install(a, reverse, reverse, b.Key, false)
	install(b, sign(second, 4, 4, 0), nil, nil, false)
	active(b, next, 3)
	recovery := sign(second, 5, 2, 3)
	install(b, recovery, nil, nil, true)
	active(b, recovery, 3)
	install(b, sign(second, 6, 3, 0), nil, nil, false)
	install(b, sign(second, 7, 4, 0), nil, nil, false)
	move := sign(third, 8, 2, 0)
	install(c, move, move, b.Key, true)
	active(c, move, 3)
	install(c, sign(third, 9, 4, 0), nil, nil, false)
	reverse = sign(first, 9, 5, 0)
	install(a, reverse, reverse, c.Key, false)
	final := sign(third, 10, 5, 0)
	install(c, final, nil, nil, true)
	active(c, final, 5)
}
