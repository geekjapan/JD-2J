// Command imports lists direct library imports without starting the candidate.
package main

import (
	"bytes"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func imports(target, path string) ([]string, error) {
	switch target {
	case "darwin":
		f, err := macho.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return darwinImports(f)
	case "linux":
		f, err := elf.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return f.ImportedLibraries()
	case "windows":
		f, err := pe.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return windowsImports(f)
	}
	return nil, fmt.Errorf("unknown target %s", target)
}

// debug/macho.ImportedLibraries omits weak, re-exported, lazy and upward loads.
func darwinImports(f *macho.File) ([]string, error) {
	var names []string
	for _, cmd := range f.Loads {
		raw := cmd.Raw()
		if len(raw) < 8 {
			return nil, fmt.Errorf("short load command")
		}
		switch f.ByteOrder.Uint32(raw) {
		case 0x0c, 0x80000018, 0x8000001f, 0x20, 0x80000023:
			if len(raw) < 24 {
				return nil, fmt.Errorf("short dylib command")
			}
			offset := f.ByteOrder.Uint32(raw[8:])
			if offset < 24 || uint64(offset) >= uint64(len(raw)) {
				return nil, fmt.Errorf("invalid dylib offset")
			}
			end := bytes.IndexByte(raw[offset:], 0)
			if end <= 0 {
				return nil, fmt.Errorf("invalid dylib name")
			}
			names = append(names, string(raw[int(offset):int(offset)+end]))
		}
	}
	return names, nil
}

// A DLL can be imported by ordinal alone. Read the descriptors, not just named symbols.
func windowsImports(f *pe.File) ([]string, error) {
	h, ok := f.OptionalHeader.(*pe.OptionalHeader64)
	if !ok || h.NumberOfRvaAndSizes <= pe.IMAGE_DIRECTORY_ENTRY_IMPORT ||
		h.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_DELAY_IMPORT] != (pe.DataDirectory{}) {
		return nil, fmt.Errorf("unsupported PE imports")
	}
	table := h.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_IMPORT]
	for _, s := range f.Sections {
		if table.VirtualAddress < s.VirtualAddress || table.VirtualAddress-s.VirtualAddress >= s.VirtualSize {
			continue
		}
		data, err := s.Data()
		if err != nil {
			return nil, err
		}
		return descriptors(data, s.VirtualAddress, table)
	}
	return nil, fmt.Errorf("missing PE import table")
}

func descriptors(data []byte, base uint32, table pe.DataDirectory) ([]string, error) {
	start := uint64(table.VirtualAddress - base)
	end := start + uint64(table.Size)
	if end > uint64(len(data)) {
		return nil, fmt.Errorf("invalid PE import bounds")
	}
	var names []string
	for row := data[start:end]; len(row) >= 20; row = row[20:] {
		if bytes.Equal(row[:20], make([]byte, 20)) && len(names) > 0 {
			return names, nil
		}
		name := binary.LittleEndian.Uint32(row[12:]) - base
		if uint64(name) >= uint64(len(data)) {
			return nil, fmt.Errorf("unsupported PE import location")
		}
		n := bytes.IndexByte(data[name:], 0)
		if n <= 0 {
			return nil, fmt.Errorf("invalid DLL name")
		}
		names = append(names, strings.ToLower(string(data[int(name):int(name)+n])))
	}
	return nil, fmt.Errorf("unterminated PE import table")
}

func main() {
	if len(os.Args) < 3 {
		log.Fatal("supply target and binaries")
	}
	result := map[string][]string{}
	for _, path := range os.Args[2:] {
		names, err := imports(os.Args[1], path)
		if err != nil {
			log.Fatal(err)
		}
		slices.Sort(names)
		result[filepath.Base(path)] = slices.Compact(append([]string{}, names...))
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		log.Fatal(err)
	}
}
