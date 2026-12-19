package wasm_test

import (
	"bytes"
	"os"
	"testing"

	"github.com/geekjapan/JD-2J/compiler/wasm"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/runtime/dsl"
)

func FuzzModule(f *testing.F) {
	data, err := os.ReadFile("../../plugins/examples/session.yaml")
	if err != nil {
		f.Fatal(err)
	}
	p, err := dsl.Parse(data)
	if err != nil {
		f.Fatal(err)
	}
	raw, err := p.Canonical()
	if err != nil {
		f.Fatal(err)
	}
	module, err := wasm.Compile(raw)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(module)
	f.Add(module[:9])
	f.Add(append(bytes.Clone(module[:9]), bytes.Repeat([]byte{0xff}, 16)...))
	f.Add(append(bytes.Clone(module), 0, 1, 0))
	f.Add(bytes.Replace(module, []byte("http.session.get"), []byte("unsupported.test"), 1))
	f.Add(bytes.Replace(module, []byte("apply"), []byte("other"), 1))
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := wasm.Verify(data)
		if bytes.Equal(data, module) && err != nil {
			t.Fatal(err)
		}
		if err != nil {
			return
		}
		if len(data) > api.MaxDocument || !bytes.Equal(m.Code, data) || m.Manifest.Runtime != "wasm" || m.Manifest.Validate() != nil {
			t.Fatal("accepted noncanonical image")
		}
	})
}
