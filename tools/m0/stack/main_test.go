package main

import (
	"path/filepath"
	"testing"
)

func TestStorage(t *testing.T) {
	storage(filepath.Join(t.TempDir(), "probe.db"))
}

func TestSandbox(t *testing.T) {
	sandbox()
}
