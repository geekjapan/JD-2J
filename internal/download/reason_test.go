package download

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Waiting does not repair an untrusted certificate, so it must not be reported as exhausted retries.
func TestUntrustedSourceIsNotExhausted(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("jd2j")) }))
	defer srv.Close()
	e := openTest(t, private(t), srv, Options{Retries: 2})
	j := add(t, e, Spec{URL: srv.URL + "/file", Name: "file"})
	if err := e.Run(t.Context(), j.ID); err == nil {
		t.Fatal("accepted an untrusted certificate")
	}
	j = state(t, e, j.ID, "failed")
	if reason := Reason(j.Failure); reason != "transfer" || j.Retries != 0 {
		t.Errorf("%q after %d retries reported as %s", j.Failure, j.Retries, reason)
	}
}
