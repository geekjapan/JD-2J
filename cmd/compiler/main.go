// Command compiler validates, optimizes and emits IR and DSL from the typed frontend.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/geekjapan/JD-2J/compiler"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

func main() {
	data, err := io.ReadAll(io.LimitReader(os.Stdin, api.MaxDocument+1))
	if err != nil || len(data) > api.MaxDocument {
		fmt.Fprintln(os.Stderr, api.Limit)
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
