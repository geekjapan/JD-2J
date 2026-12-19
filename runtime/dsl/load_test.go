package dsl_test

import (
	"bytes"
	"os"
	"testing"

	backend "github.com/geekjapan/JD-2J/compiler/wasm"
	"github.com/geekjapan/JD-2J/runtime/dsl"
	"github.com/geekjapan/JD-2J/runtime/wasm"
)

func formats(t testing.TB) ([]byte, []byte) {
	t.Helper()
	data, err := os.ReadFile("../../plugins/examples/direct.yaml")
	if err != nil {
		t.Fatal(err)
	}
	p, err := dsl.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	text, err := dsl.Encode(p)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := p.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	image, err := backend.Compile(raw)
	if err != nil {
		t.Fatal(err)
	}
	return text, image
}

func TestJSONLoadBoundaries(t *testing.T) {
	data, image := formats(t)
	a, err := dsl.Load(data)
	if err != nil {
		t.Fatal(err)
	}
	p, err := wasm.Load(image)
	if err != nil {
		t.Fatal(err)
	}
	m := p.Manifest()
	m.Runtime = "dsl"
	if a.Manifest().Digest() != m.Digest() {
		t.Fatal("descriptor drift")
	}
	for _, bad := range [][]byte{
		bytes.Replace(data, []byte(`"schema":`), []byte(`"schema":"1.0","schema":`), 1),
		bytes.Replace(data, []byte(`"schema":`), []byte(`"Schema":`), 1),
		append(bytes.Clone(data), []byte("{}")...),
	} {
		if _, err := dsl.Load(bad); err == nil {
			t.Fatal("non-canonical shape accepted")
		}
	}
	image[len(image)-1] ^= 1
	if _, err := wasm.Load(image); err == nil {
		t.Fatal("modified guest accepted")
	}
}

func BenchmarkLoad(b *testing.B) {
	text, image := formats(b)
	b.Run("dsl", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := dsl.Load(text); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("wasm", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := wasm.Load(image); err != nil {
				b.Fatal(err)
			}
		}
	})
}
