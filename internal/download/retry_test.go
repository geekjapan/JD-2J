package download

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// Retry requeues only a failed job that made exactly the same plain request.
func TestRetryMatchesTheSameRequestOnly(t *testing.T) {
	e, err := Open(private(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	size := int64(4)
	// Loopback is refused without a fixture origin, so these jobs fail without a network.
	base := Spec{URL: "http://127.0.0.1:9/a", Name: "a", SHA256: strings.Repeat("A", 64), Size: &size, Priority: 1, Parts: 2}
	failed := add(t, e, base)
	confirmed, err := e.AddConfirmed(Spec{URL: "http://127.0.0.1:9/b", Name: "b"}, time.Now().Add(time.Minute).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{failed.ID, confirmed.ID} {
		if err := e.Run(t.Context(), id); err == nil {
			t.Fatal("a loopback URL was fetched")
		}
		if j, err := e.Get(id); err != nil || j.State != "failed" {
			t.Fatalf("the refused job is %+v: %v", j, err)
		}
	}
	other := int64(5)
	for name, spec := range map[string]Spec{
		"url":       {URL: "http://127.0.0.1:9/x", Name: "a", SHA256: base.SHA256, Size: &size, Priority: 1, Parts: 2},
		"hash":      {URL: base.URL, Name: "a", Size: &size, Priority: 1, Parts: 2},
		"no size":   {URL: base.URL, Name: "a", SHA256: base.SHA256, Priority: 1, Parts: 2},
		"size":      {URL: base.URL, Name: "a", SHA256: base.SHA256, Size: &other, Priority: 1, Parts: 2},
		"priority":  {URL: base.URL, Name: "a", SHA256: base.SHA256, Size: &size, Parts: 2},
		"parts":     {URL: base.URL, Name: "a", SHA256: base.SHA256, Size: &size, Priority: 1},
		"confirmed": {URL: "http://127.0.0.1:9/b", Name: "b"},
	} {
		if _, err := e.Retry(spec); !errors.Is(err, ErrState) {
			t.Errorf("a request with another %s retried a job: %v", name, err)
		}
	}
	same := base
	same.SHA256 = strings.ToLower(base.SHA256)
	j, err := e.Retry(same)
	if err != nil || j.ID != failed.ID || j.State != "queued" {
		t.Fatalf("the same request did not requeue the job: %+v %v", j, err)
	}
	if _, err := e.Retry(same); !errors.Is(err, ErrState) {
		t.Fatalf("a second retry requeued a job that is no longer failed: %v", err)
	}
	if h, err := e.Holder("a"); err != nil || h.ID != failed.ID {
		t.Fatalf("Holder did not find the job: %+v %v", h, err)
	}
	if _, err := e.Holder("none"); !errors.Is(err, ErrState) {
		t.Fatalf("Holder found a job for a free name: %v", err)
	}
}

// One part is the default, so a request that omits it matches a job saved with one part.
func TestRetryDefaultParts(t *testing.T) {
	e, err := Open(private(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	j := add(t, e, Spec{URL: "http://127.0.0.1:9/a", Name: "a", Parts: 1})
	if err := e.Run(t.Context(), j.ID); err == nil {
		t.Fatal("a loopback URL was fetched")
	}
	if r, err := e.Retry(Spec{URL: "http://127.0.0.1:9/a", Name: "a"}); err != nil || r.ID != j.ID {
		t.Fatalf("parts 0 did not match parts 1: %+v %v", r, err)
	}
}
