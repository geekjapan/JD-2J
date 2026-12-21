// Command imports lists direct library imports without starting the candidate.
package main

import (
	"debug/elf"
	"debug/macho"
	"debug/pe"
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
		return f.ImportedLibraries()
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
		// debug/pe has no implementation of ImportedLibraries.
		symbols, err := f.ImportedSymbols()
		if err != nil {
			return nil, err
		}
		libs := []string{}
		for _, symbol := range symbols {
			_, library, ok := strings.Cut(symbol, ":")
			if !ok || library == "" {
				return nil, fmt.Errorf("unknown PE import")
			}
			libs = append(libs, strings.ToLower(library))
		}
		if len(libs) > 0 {
			return libs, nil
		}
	}
	return nil, fmt.Errorf("missing or unknown imports for %s", target)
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
