package wasm

import (
	"context"
	"testing"
	"time"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/tetratelabs/wazero"
)

// Construct small, valid probes without a toolchain or binary fixtures.
func probe(module, field string, pages byte, instructions ...byte) []byte {
	b := []byte("\x00asm\x01\x00\x00\x00")
	section := func(id byte, payload ...byte) {
		b = append(b, id, byte(len(payload)))
		b = append(b, payload...)
	}
	section(1, 1, 0x60, 0, 0)
	index := byte(0)
	if module != "" {
		item := append([]byte{1, byte(len(module))}, module...)
		item = append(item, byte(len(field)))
		item = append(item, field...)
		section(2, append(item, 0, 0)...)
		index = 1
	}
	section(3, 1, 0)
	if pages != 0 {
		section(5, 1, 0, pages)
	}
	section(7, 1, 3, 'r', 'u', 'n', 0, index)
	body := append([]byte{1, byte(len(instructions) + 2), 0}, instructions...)
	section(10, append(body, 0x0b)...)
	return b
}

func TestWASMIsolation(t *testing.T) {
	ctx := t.Context()
	check := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter())
	defer check.Close(ctx)
	for name, code := range map[string][]byte{
		"filesystem": probe("wasi_snapshot_preview1", "path_open", 0, 0x10, 0),
		"network":    probe("wasi_snapshot_preview1", "sock_accept", 0, 0x10, 0),
		"process":    probe("env", "system", 0, 0x10, 0),
		"host":       probe("jd2j.v1", "execute", 0, 0x10, 0),
		"initial":    probe("", "", 2),
		"trap":       probe("", "", 0, 0x00),
	} {
		if _, err := check.CompileModule(ctx, code); err != nil {
			t.Fatal(name, err)
		}
		if _, err := Load(code); err == nil {
			t.Fatal("accepted unverified module", name)
		}
		if err := new(invocation).run(ctx, code, 65536, "run"); err != api.Denied {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// Trap unless memory.grow returns -1 at the one-page limit.
	grow := probe("", "", 1, 0x41, 1, 0x40, 0, 0x41, 0x7f, 0x47, 0x04, 0x40, 0, 0x0b)
	if err := new(invocation).run(ctx, grow, 65536, "run"); err != nil {
		t.Fatal(err)
	}
	if err := new(invocation).run(ctx, grow, 2*65536, "run"); err != api.Denied {
		t.Fatal("growth control", err)
	}
}

func TestWASMStop(t *testing.T) {
	loop := probe("", "", 0, 0x03, 0x40, 0x0c, 0, 0x0b)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()
	deadline, _ := ctx.Deadline()
	if err := new(invocation).run(ctx, loop, 65536, "run"); err != api.Limit {
		t.Fatal(err)
	}
	elapsed := time.Since(deadline)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	at := make(chan time.Time, 1)
	time.AfterFunc(40*time.Millisecond, func() { at <- time.Now(); stop() })
	if err := new(invocation).run(ctx, loop, 65536, "run"); err != api.Cancelled {
		t.Fatal(err)
	}
	delay := time.Since(<-at)
	if elapsed > 2*time.Second || delay > 2*time.Second {
		t.Fatal(elapsed, delay)
	}
	t.Logf("wasm-stop deadline_us=%d cancel_us=%d", elapsed.Microseconds(), delay.Microseconds())
}
