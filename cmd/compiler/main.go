// Command compiler validates, optimizes and emits IR and DSL, or a verified WebAssembly module.
package main

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/geekjapan/JD-2J/compiler"
	"github.com/geekjapan/JD-2J/compiler/wasm"
	"github.com/geekjapan/JD-2J/internal/update"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == "-verify-package" {
		key, err := hex.DecodeString(os.Args[2])
		data, readErr := update.Read(os.Stdin)
		if err != nil || readErr != nil || !update.VerifySignature(key, data) {
			fmt.Fprintln(os.Stderr, api.Denied)
			os.Exit(1)
		}
		return
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, api.MaxDocument+1))
	if err != nil || len(data) > api.MaxDocument {
		fmt.Fprintln(os.Stderr, api.Limit)
		os.Exit(1)
	}
	if len(os.Args) == 2 && (os.Args[1] == "-wasm" || os.Args[1] == "-package") {
		emit := wasm.Compile
		if os.Args[1] == "-package" {
			emit = update.Prepare
		}
		module, err := emit(data)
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
