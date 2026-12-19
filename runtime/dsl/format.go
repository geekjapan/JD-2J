// Package dsl implements the text form of Plugin IR.
package dsl

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"unicode/utf8"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/pkg/pluginir"
	"go.yaml.in/yaml/v3"
)

func Parse(data []byte) (pluginir.Program, error) {
	var empty pluginir.Program
	if len(data) > api.MaxDocument || !utf8.Valid(data) {
		return empty, api.Invalid
	}
	// Small JSON programs fit the YAML node budget. Accept only the canonical IR shape.
	if len(data) > 0 && len(data) <= 65536 && data[0] == '{' && bytes.IndexFunc(data, unsafeYAML) < 0 {
		var compact bytes.Buffer
		if json.Compact(&compact, data) == nil {
			if p, err := pluginir.Parse(compact.Bytes()); err == nil {
				return p, nil
			}
		}
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if dec.Decode(&doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode || dec.Decode(&yaml.Node{}) != io.EOF {
		return empty, api.Invalid
	}
	count := 0
	if !plain(doc.Content[0], 0, &count) {
		return empty, api.Invalid
	}
	var obj map[string]any
	if doc.Decode(&obj) != nil {
		return empty, api.Invalid
	}
	input, err := json.Marshal(obj)
	if err != nil {
		return empty, api.Invalid
	}
	var program pluginir.Program
	if json.Unmarshal(input, &program) != nil {
		return empty, api.Invalid
	}
	canonical, err := program.Canonical()
	if err != nil {
		return empty, err
	}
	// Compare the complete shape, including case-sensitive keys and omitted optional fields.
	var normalized map[string]any
	reader := json.NewDecoder(bytes.NewReader(canonical))
	reader.UseNumber()
	if reader.Decode(&normalized) != nil {
		return empty, api.Invalid
	}
	round, err := json.Marshal(normalized)
	if err != nil || !bytes.Equal(round, input) {
		return empty, api.Invalid
	}
	return program, nil
}

func plain(n *yaml.Node, depth int, count *int) bool {
	*count++
	if depth > 80 || *count > 65536 || n.Anchor != "" || n.Style&yaml.TaggedStyle != 0 {
		return false
	}
	switch n.Kind {
	case yaml.MappingNode:
		seen := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || k.ShortTag() != "!!str" || seen[k.Value] {
				return false
			}
			seen[k.Value] = true
		}
	case yaml.SequenceNode:
	case yaml.ScalarNode:
		switch n.ShortTag() {
		case "!!str":
			return true
		case "!!bool":
			return n.Value == "true" || n.Value == "false"
		case "!!int":
			v, err := strconv.ParseInt(n.Value, 10, 64)
			return err == nil && strconv.FormatInt(v, 10) == n.Value
		}
		return false
	default:
		return false
	}
	for _, child := range n.Content {
		if !plain(child, depth+1, count) {
			return false
		}
	}
	return true
}

func unsafeYAML(r rune) bool {
	return r >= 0x7f && r <= 0x9f || r == 0xfffe || r == 0xffff || r == 0xfeff
}

func Encode(p pluginir.Program) ([]byte, error) {
	b, err := p.Canonical()
	if err != nil {
		return nil, err
	}
	// JSON flow style preserves integers. YAML treats raw C1 characters as breaks or errors.
	var out bytes.Buffer
	for len(b) != 0 {
		r, n := utf8.DecodeRune(b)
		if unsafeYAML(r) {
			fmt.Fprintf(&out, "\\u%04x", r)
		} else {
			out.Write(b[:n])
		}
		if out.Len() > api.MaxDocument {
			return nil, api.Limit
		}
		b = b[n:]
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, out.Bytes(), "", "  "); err != nil {
		return nil, api.Invalid
	}
	if pretty.Len() <= api.MaxDocument {
		return pretty.Bytes(), nil
	}
	return out.Bytes(), nil
}
