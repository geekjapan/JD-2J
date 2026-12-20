package machine

import (
	"encoding/json"
	"io"
	"regexp"
	"regexp/syntax"
	"strings"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"golang.org/x/net/html"
)

func extract(op, src, key, attr string) (string, error) {
	if len(src) > 1<<20 {
		return "", api.Limit
	}
	switch op {
	case "html.attr":
		z := html.NewTokenizer(strings.NewReader(src))
		for {
			switch z.Next() {
			case html.ErrorToken:
				return "", api.Invalid
			case html.StartTagToken, html.SelfClosingTagToken:
				tag, more := z.TagName()
				if !strings.EqualFold(string(tag), key) {
					continue
				}
				for more {
					k, v, hasMore := z.TagAttr()
					if strings.EqualFold(string(k), attr) {
						return string(v), nil
					}
					more = hasMore
				}
				return "", api.Invalid
			}
		}
	case "json.string":
		d := json.NewDecoder(strings.NewReader(src))
		if t, err := d.Token(); err != nil || t != json.Delim('{') {
			return "", api.Invalid
		}
		seen := map[string]bool{}
		var result *string
		for d.More() {
			token, err := d.Token()
			name, ok := token.(string)
			if err != nil || !ok || seen[name] {
				return "", api.Invalid
			}
			if len(seen) >= 4096 {
				return "", api.Limit
			}
			seen[name] = true
			if name == key {
				if d.Decode(&result) != nil || result == nil {
					return "", api.Invalid
				}
			} else if d.Decode(new(json.RawMessage)) != nil {
				return "", api.Invalid
			}
		}
		if t, err := d.Token(); err != nil || t != json.Delim('}') || result == nil || d.Decode(new(json.RawMessage)) != io.EOF {
			return "", api.Invalid
		}
		return *result, nil
	case "regex":
		re, err := boundedPattern(src, key)
		if err != nil {
			return "", err
		}
		indexes := re.FindStringSubmatchIndex(src)
		if len(indexes) == 4 && indexes[2] >= 0 {
			return src[indexes[2]:indexes[3]], nil
		}
	}
	return "", api.Invalid
}

func boundedPattern(src, key string) (*regexp.Regexp, error) {
	if len(src) > 1<<20 || len(key) > 1024 {
		return nil, api.Limit
	}
	tree, err := syntax.Parse(key, syntax.Perl)
	if err != nil {
		return nil, api.Invalid
	}
	machine, err := syntax.Compile(tree.Simplify())
	if err != nil || len(machine.Inst) > 4096 || len(machine.Inst) > 32<<20/(len(src)+1) {
		return nil, api.Limit
	}
	re, err := regexp.Compile(key)
	if err != nil {
		return nil, api.Invalid
	}
	return re, nil
}
