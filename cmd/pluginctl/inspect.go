package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/geekjapan/JD-2J/internal/inspect"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

// The typed decoder accepts duplicate and case-folded names, including replay and url.
func uniqueFields(dec *json.Decoder, depth int) bool {
	token, err := dec.Token()
	if err != nil || depth > 4 {
		return false
	}
	open, ok := token.(json.Delim)
	if !ok {
		return true
	}
	seen := make(map[string]bool)
	for dec.More() {
		if open == '{' {
			key, err := dec.Token()
			name, ok := key.(string)
			if err != nil || !ok || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz_") != "" || seen[name] {
				return false
			}
			seen[name] = true
		}
		if !uniqueFields(dec, depth+1) {
			return false
		}
	}
	_, err = dec.Token()
	return err == nil
}

func inspectLink(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	flags := flag.NewFlagSet("inspect", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	rt := flags.String("runtime", "dsl", "dsl or wasm")
	origin := flags.String("live", "", "allow live GET at this origin instead of replay")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		return api.Invalid
	}
	raw, err := io.ReadAll(io.LimitReader(in, api.MaxDocument+1))
	if err != nil || len(raw) > api.MaxDocument || !utf8.Valid(raw) {
		return api.Invalid
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var c inspect.Check
	if decoder.Decode(&c) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF || !uniqueFields(json.NewDecoder(bytes.NewReader(raw)), 0) {
		return api.Invalid
	}
	report, err := inspect.Run(ctx, c, *rt, *origin)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(report)
}
