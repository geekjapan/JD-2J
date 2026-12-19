// Package legacy supervises an optional, isolated Java adapter.
package legacy

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"io"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/pkg/protocol"
)

const maxMessage = 65536

func seal(key, body []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(body)
	return mac.Sum(nil)
}

func send(w io.Writer, key []byte, f protocol.Frame) error {
	f.Authentication = nil
	unsigned, err := f.Marshal()
	if err != nil {
		return err
	}
	f.Authentication = seal(key, unsigned)
	message, err := f.Marshal()
	if err != nil {
		return err
	}
	if len(message) > maxMessage {
		return api.Limit
	}
	data := binary.BigEndian.AppendUint32(nil, uint32(len(message)))
	data = append(data, message...)
	if n, err := w.Write(data); err != nil || n != len(data) {
		return api.Unavailable
	}
	return nil
}

func receive(r io.Reader, key []byte, id string) (protocol.Frame, error) {
	var length [4]byte
	if _, err := io.ReadFull(r, length[:]); err != nil {
		return protocol.Frame{}, api.Unavailable
	}
	n := binary.BigEndian.Uint32(length[:])
	if n <= 34 || n > maxMessage {
		return protocol.Frame{}, api.Limit
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return protocol.Frame{}, api.Unavailable
	}
	// The canonical Protobuf frame ends in bytes field 5, length 32.
	if data[n-34] != 0x2a || data[n-33] != 32 || !hmac.Equal(seal(key, data[:n-34]), data[n-32:]) {
		return protocol.Frame{}, api.Denied
	}
	f, err := protocol.Parse(data)
	if err != nil || f.RequestID != id || len(f.Authentication) != 32 {
		return protocol.Frame{}, api.Denied
	}
	return f, nil
}

func exchange(w io.Writer, r io.Reader, key []byte, id string, req api.Request) (api.Result, error) {
	data, err := json.Marshal(req)
	if err != nil {
		return api.Result{}, api.Invalid
	}
	if err = send(w, key, protocol.Frame{Version: protocol.Version, RequestID: id, Kind: "request", JSON: data}); err != nil {
		return api.Result{}, err
	}
	f, err := receive(r, key, id)
	if err != nil {
		return api.Result{}, err
	}
	switch f.Kind {
	case "result":
		return api.Decode[api.Result](f.JSON)
	case "error":
		failure, err := api.Decode[protocol.Failure](f.JSON)
		if err != nil {
			return api.Result{}, api.Invalid
		}
		return api.Result{}, failure.Code
	default:
		return api.Result{}, api.Denied
	}
}
