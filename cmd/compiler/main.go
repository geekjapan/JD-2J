// Command compiler validates, optimizes and emits IR and DSL, or a verified WebAssembly module.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/geekjapan/JD-2J/compiler"
	"github.com/geekjapan/JD-2J/compiler/wasm"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

func main() {
	data, err := io.ReadAll(io.LimitReader(os.Stdin, api.MaxDocument+1))
	if err != nil || len(data) > api.MaxDocument {
		fmt.Fprintln(os.Stderr, api.Limit)
		os.Exit(1)
	}
	if len(os.Args) == 2 && os.Args[1] == "-wasm" {
		module, err := wasm.Compile(data)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if _, err = os.Stdout.Write(module); err != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, api.Invalid)
		os.Exit(1)
	}
	out, err := compiler.Compile(data)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if json.NewEncoder(os.Stdout).Encode(out) != nil {
		os.Exit(1)
	}
}
