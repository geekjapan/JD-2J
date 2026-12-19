// Package protocol encodes the fixed Protobuf framing used by the runtime adapters.
package protocol

import (
	"bytes"
	"encoding/json"
	"unicode/utf8"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/pkg/pluginir"
	"google.golang.org/protobuf/encoding/protowire"
)

const Version = 1
const MaxFrame = api.MaxDocument + 256

type Frame struct {
	Version        uint32
	RequestID      string
	Kind           string
	JSON           []byte
	Authentication []byte
}

type Failure struct {
	API  string    `json:"api"`
	Code api.Fault `json:"code"`
}

func (f Frame) validatePayload() error {
	var version string
	switch f.Kind {
	case "ir":
		_, err := pluginir.Parse(f.JSON)
		return err
	case "manifest":
		m, err := api.Decode[api.Manifest](f.JSON)
		if err != nil {
			return err
		}
		return m.Validate()
	case "plan":
		p, err := api.Decode[api.Plan](f.JSON)
		if err != nil {
			return err
		}
		version = p.API
	case "result":
		r, err := api.Decode[api.Result](f.JSON)
		if err != nil {
			return err
		}
		version = r.API
	case "request":
		r, err := api.Decode[api.Request](f.JSON)
		if err != nil || !r.Method.Valid() {
			return api.Invalid
		}
		version = r.API
	case "error":
		r, err := api.Decode[Failure](f.JSON)
		if err != nil || api.Public(r.Code) != r.Code {
			return api.Invalid
		}
		version = r.API
	default:
		return api.Unsupported
	}
	if version != api.Version {
		return api.UnknownVersion
	}
	return nil
}

func (f Frame) Marshal() ([]byte, error) {
	if f.Version != Version {
		return nil, api.UnknownVersion
	}
	if !api.Identifier(f.RequestID) {
		return nil, api.Invalid
	}
	if len(f.JSON) > api.MaxDocument || !utf8.Valid(f.JSON) || !json.Valid(f.JSON) || f.JSON[0] != '{' {
		return nil, api.Invalid
	}
	if err := f.validatePayload(); err != nil {
		return nil, err
	}
	if len(f.Authentication) != 0 && len(f.Authentication) != 32 {
		return nil, api.Invalid
	}
	b := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), uint64(f.Version))
	for i, field := range [][]byte{[]byte(f.RequestID), []byte(f.Kind), f.JSON, f.Authentication} {
		if len(field) > 0 {
			b = protowire.AppendBytes(protowire.AppendTag(b, protowire.Number(i+2), protowire.BytesType), field)
		}
	}
	return b, nil
}

func Parse(b []byte) (Frame, error) {
	if len(b) > MaxFrame {
		return Frame{}, api.Limit
	}
	raw := b
	var f Frame
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 || num < 1 || num > 5 {
			return Frame{}, api.Invalid
		}
		b = b[n:]
		if num == 1 {
			if typ != protowire.VarintType {
				return Frame{}, api.Invalid
			}
			v, n := protowire.ConsumeVarint(b)
			if n < 0 {
				return Frame{}, api.Invalid
			}
			if v != Version {
				return Frame{}, api.UnknownVersion
			}
			f.Version = uint32(v)
			b = b[n:]
			continue
		}
		if typ != protowire.BytesType {
			return Frame{}, api.Invalid
		}
		value, n := protowire.ConsumeBytes(b)
		if n < 0 {
			return Frame{}, api.Invalid
		}
		b = b[n:]
		switch num {
		case 2:
			f.RequestID = string(value)
		case 3:
			f.Kind = string(value)
		case 4:
			f.JSON = bytes.Clone(value)
		case 5:
			f.Authentication = bytes.Clone(value)
		}
	}
	out, err := f.Marshal()
	if err != nil {
		return Frame{}, err
	}
	if !bytes.Equal(raw, out) {
		return Frame{}, api.Invalid
	}
	return f, nil
}
