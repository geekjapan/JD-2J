// Command compat observes one offline invocation. It has no transfer or update command.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/geekjapan/JD-2J/internal/broker"
	"github.com/geekjapan/JD-2J/internal/observation"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/runtime/dsl"
	"github.com/geekjapan/JD-2J/runtime/wasm"
)

type job struct {
	WASM    []byte            `json:"wasm"`
	DSL     []byte            `json:"dsl"`
	Request api.Request       `json:"request"`
	Input   observation.Input `json:"input"`
	Replay  broker.Replay     `json:"replay"`
}

type failure string

func (f failure) Error() string { return string(f) }

func run(ctx context.Context, reader io.Reader, writer io.Writer, mode string) error {
	data, err := io.ReadAll(io.LimitReader(reader, 2*api.MaxDocument+1))
	if err != nil || len(data) > 2*api.MaxDocument {
		return api.Limit
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var j job
	if decoder.Decode(&j) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return api.Invalid
	}
	if (j.DSL == nil) == (j.WASM == nil) {
		return api.Invalid
	}
	load, src := dsl.LoadObservation, j.DSL
	if j.WASM != nil {
		load, src = wasm.LoadObservation, j.WASM
	}
	if mode == "-feature" {
		load = dsl.LoadFeature
		if j.WASM != nil {
			load = wasm.LoadFeature
		}
	} else if mode == "-native-replay" {
		load = dsl.Load
		if j.WASM != nil {
			load = wasm.Load
		}
	}
	p, err := load(src)
	if err != nil {
		return failure("load_" + api.Public(err).Error())
	}
	out, err := broker.Inspect(ctx, p, j.Request, j.Input, j.Replay)
	if mismatch, ok := err.(broker.Mismatch); ok {
		return failure(mismatch.Error())
	}
	if err != nil {
		return failure("runtime_" + api.Public(err).Error())
	}
	return json.NewEncoder(writer).Encode(out)
}

func execute(args []string, reader io.Reader, writer io.Writer) error {
	if len(args) == 0 {
		return run(context.Background(), reader, writer, "")
	}
	if len(args) == 1 && (args[0] == "-native-replay" || args[0] == "-feature") {
		return run(context.Background(), reader, writer, args[0])
	}
	if len(args) != 1 || args[0] != "-check-dsl" && args[0] != "-check-wasm" {
		return api.Invalid
	}
	data, err := io.ReadAll(io.LimitReader(reader, api.MaxDocument+1))
	if err != nil || len(data) > api.MaxDocument {
		return api.Limit
	}
	load := dsl.Load
	if args[0] == "-check-wasm" {
		load = wasm.Load
	}
	p, err := load(data)
	if err != nil {
		return err
	}
	return json.NewEncoder(writer).Encode(p.Manifest())
}

func main() {
	if err := execute(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		if phase, ok := err.(failure); ok {
			fmt.Fprintln(os.Stderr, phase)
		} else {
			fmt.Fprintln(os.Stderr, api.Public(err))
		}
		os.Exit(1)
	}
}
