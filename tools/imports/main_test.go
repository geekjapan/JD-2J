package main

import (
	"debug/macho"
	"debug/pe"
	"encoding/binary"
	"slices"
	"testing"
)

func TestDylibLoads(t *testing.T) {
	for _, kind := range []uint32{0xc, 0x80000018, 0x8000001f, 0x20, 0x80000023} {
		raw := make(macho.LoadBytes, 32)
		binary.LittleEndian.PutUint32(raw, kind)
		binary.LittleEndian.PutUint32(raw[8:], 24)
		copy(raw[24:], "Library")
		file := &macho.File{ByteOrder: binary.LittleEndian, Loads: []macho.Load{raw}}
		if names, err := darwinImports(file); err != nil || !slices.Equal(names, []string{"Library"}) {
			t.Fatal(kind, names, err)
		}
		raw[31] = 1
		if _, err := darwinImports(file); err == nil {
			t.Fatal("unterminated import")
		}
	}
}

func TestOrdinalDLL(t *testing.T) {
	const base = 4096
	table := pe.DataDirectory{VirtualAddress: base, Size: 40}
	data := make([]byte, 72)
	binary.LittleEndian.PutUint32(data, base+40)
	binary.LittleEndian.PutUint32(data[12:], base+56)
	binary.LittleEndian.PutUint64(data[40:], 1<<63|1)
	copy(data[56:], "External.DLL")
	if names, err := descriptors(data, base, table); err != nil || !slices.Equal(names, []string{"external.dll"}) {
		t.Fatal(names, err)
	}
	table.Size = 20
	if _, err := descriptors(data, base, table); err == nil {
		t.Fatal("short table")
	}
	hdr := &pe.OptionalHeader64{NumberOfRvaAndSizes: 16}
	hdr.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_DELAY_IMPORT].Size = 20
	if _, err := windowsImports(&pe.File{OptionalHeader: hdr}); err == nil {
		t.Fatal("delay import")
	}
}
