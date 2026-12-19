package main

import "testing"

func TestLocalWindow(t *testing.T) {
	for _, raw := range []string{"http://127.0.0.1", "http://[::1]/", "http://127.0.0.1:5000", "http://[::1]:8080/"} {
		if _, err := endpoint(raw); err != nil {
			t.Error(raw)
		}
	}
	for _, raw := range []string{"http://localhost:42", "http://other.invalid:42", "http://127.0.0.1:0", "http://127.0.0.1:001", "http://127.0.0.1:4/v1/jobs", "http://127.0.0.1:4?a", "http://user@127.0.0.1:8", "file:///tmp/x", "javascript:1"} {
		if _, err := endpoint(raw); err == nil {
			t.Error(raw)
		}
	}
}
