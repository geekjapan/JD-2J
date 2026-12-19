// Package wasm compiles canonical plugin IR to WebAssembly 1.0.
package wasm

import (
	"bytes"
	"encoding/binary"
	"maps"
	"strconv"

	"github.com/geekjapan/JD-2J/internal/machine"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	ir "github.com/geekjapan/JD-2J/pkg/pluginir"
)

const (
	prefix      = "\x00asm\x01\x00\x00\x00\x00"
	sectionName = "\x09jd2j.ir/1"
	Host        = "jd2j.v1"
	i64         = 0x7e
	i32         = 0x7f
)

type Call struct {
	Node  ir.Node
	Kinds [3]string
}

type Module struct {
	Schema   string
	Manifest api.Manifest
	Code     []byte
	Calls    []Call
}

func Compile(data []byte) ([]byte, error) {
	p, err := ir.Parse(data)
	if err != nil {
		return nil, err
	}
	if p.Manifest.Runtime != "dsl" {
		return nil, api.Unsupported
	}
	p.Manifest.Runtime = "wasm"
	raw, err := p.Canonical()
	if err != nil {
		return nil, err
	}
	module, err := emit(p, raw)
	return module.Code, err
}

// Verify reconstructs all instructions and call sites. No guest-selected imports or start section.
func Verify(data []byte) (Module, error) {
	if len(data) > api.MaxDocument || !bytes.HasPrefix(data, []byte(prefix)) {
		return Module{}, api.Invalid
	}
	size, n := binary.Uvarint(data[len(prefix):])
	start := len(prefix) + n
	if n <= 0 || size > uint64(len(data)-start) {
		return Module{}, api.Invalid
	}
	custom := data[start : start+int(size)]
	if !bytes.HasPrefix(custom, []byte(sectionName)) {
		return Module{}, api.UnknownVersion
	}
	raw := custom[len(sectionName):]
	p, err := ir.Parse(raw)
	if err != nil {
		return Module{}, err
	}
	if p.Manifest.Runtime != "wasm" {
		return Module{}, api.Unsupported
	}
	generated, err := emit(p, raw)
	if err != nil {
		return Module{}, err
	}
	if !bytes.Equal(data, generated.Code) {
		return Module{}, api.Denied
	}
	return generated, nil
}

type code []byte

func (b *code) op(instructions ...byte)      { *b = append(*b, instructions...) }
func (b *code) index(n int)                  { *b = binary.AppendUvarint(*b, uint64(n)) }
func (b *code) vector(data []byte)           { b.index(len(data)); b.op(data...) }
func (b *code) section(id byte, data []byte) { b.op(id); b.vector(data) }
func (b *code) constant(v int64) {
	// WASM uses signed LEB128, not Go's zig-zag varints.
	b.op(0x42)
	for {
		low := byte(v) & 0x7f
		v >>= 7
		if v == 0 && low < 64 || v == -1 && low >= 64 {
			b.op(low)
			return
		}
		b.op(low | 0x80)
	}
}

func emit(p ir.Program, raw []byte) (Module, error) {
	if err := machine.Supported(p); err != nil {
		return Module{}, err
	}
	m := Module{Schema: p.Schema, Manifest: p.Manifest}
	b := code(prefix)
	b.vector(append([]byte(sectionName), raw...))
	b.section(1, []byte{3, 0x60, 0, 1, i32, 0x60, 4, i64, i64, i64, i64, 1, i64, 0x60, 0, 0})
	imports := code{2}
	for i, name := range []string{"tick", "apply"} {
		imports.vector([]byte(Host))
		imports.vector([]byte(name))
		imports.op(0, byte(i))
	}
	b.section(2, imports)
	var types, exports, bodies code
	types.index(len(p.Functions))
	exports.index(len(p.Functions))
	bodies.index(len(p.Functions))
	for i, fn := range p.Functions {
		types.op(2)
		exports.vector([]byte(fn.Method))
		exports.op(0)
		exports.index(i + 2)
		f := function{module: &m}
		f.block(fn.Body, map[string]int{})
		var body code
		if f.locals > 0 {
			body.op(1)
			body.index(f.locals)
			body.op(i64)
		} else {
			body.op(0)
		}
		body.op(f.code...)
		body.op(0x0b)
		bodies.vector(body)
	}
	b.section(3, types)
	b.section(7, exports)
	b.section(10, bodies)
	if len(b) > api.MaxDocument {
		return Module{}, api.Limit
	}
	m.Code = b
	return m, nil
}

type function struct {
	code
	module *Module
	locals int
}

func (f *function) block(nodes []ir.Node, outer map[string]int) {
	env := maps.Clone(outer)
	for _, n := range nodes {
		f.node(n, env)
	}
}

func (f *function) local(op byte, id int) { f.op(op); f.index(id) }

func (f *function) node(n ir.Node, env map[string]int) {
	f.op(0x10, 0, 0x04, 0x40, 0x0f, 0x0b) // if tick() failed, return
	if n.Op == "or" {
		f.node(n.Args[0], env)
		f.op(0xa7, 0x04, i64)
		f.constant(1)
		f.op(0x05)
		f.node(n.Args[1], env)
		f.op(0x0b)
		return
	}
	for _, a := range n.Args {
		f.node(a, env)
	}
	switch n.Op {
	case "let", "set":
		if n.Op == "let" {
			env[n.Name] = f.locals
			f.locals++
		}
		f.local(0x21, env[n.Name])
	case "var":
		f.local(0x20, env[n.Name])
		if n.Type == "string" || n.Type == "optional" {
			f.apply(n, []ir.Node{{Type: n.Type}})
		}
	case "if":
		f.op(0xa7, 0x04, 0x40)
		f.block(n.Body, env)
		if len(n.Else) > 0 {
			f.op(0x05)
			f.block(n.Else, env)
		}
		f.op(0x0b)
	case "repeat":
		counter := f.locals
		f.locals++
		f.constant(int64(n.Count))
		f.local(0x21, counter)
		f.op(0x03, 0x40) // loop
		f.block(n.Body, env)
		f.local(0x20, counter)
		f.constant(1)
		f.op(0x7d) // i64.sub
		f.local(0x22, counter)
		f.op(0xa7, 0x0d, 0, 0x0b) // wrap, br_if 0, end
	case "return":
		f.op(0x0f)
	case "i32", "i64":
		v, _ := strconv.ParseInt(n.Text, 10, 64)
		f.constant(v)
	case "bool":
		if n.Text == "true" {
			f.constant(1)
		} else {
			f.constant(0)
		}
	case "multiply":
		f.op(0x7e) // i64.mul
		if n.Type == "i32" {
			f.op(0xa7, 0xac)
		} // wrap and sign extend
	case "eq":
		if t := n.Args[0].Type; t == "string" || t == "optional" {
			f.apply(n, n.Args)
		} else {
			f.op(0x51, 0xad)
		}
	default:
		f.apply(n, n.Args)
		if n.Op == "fail" || n.Op == "temporary" || n.Op == "not.found" {
			f.op(0x0f)
		}
	}
}

func (f *function) apply(n ir.Node, args []ir.Node) {
	n.Args = nil
	c := Call{Node: n}
	for i, v := range args {
		c.Kinds[i] = v.Type
	}
	for i := len(args); i < len(c.Kinds); i++ {
		f.constant(0)
	}
	f.constant(int64(len(f.module.Calls)))
	f.module.Calls = append(f.module.Calls, c)
	f.op(0x10, 1)
	if n.Type == "void" {
		f.op(0x1a)
	}
}
