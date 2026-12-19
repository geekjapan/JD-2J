package legacy

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"testing"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/pkg/protocol"
)

func TestAuthenticatedFrame(t *testing.T) {
	key := make([]byte, 32)
	rand.Read(key)
	var data bytes.Buffer
	f := protocol.Frame{Version: 1, Kind: "result", RequestID: "r1", JSON: []byte(`{"api":"1.0","status":"ok"}`)}
	if err := send(&data, key, f); err != nil {
		t.Fatal(err)
	}
	good := data.Bytes()
	if got, err := receive(bytes.NewReader(good), key, "r1"); err != nil || !bytes.Equal(f.JSON, got.JSON) {
		t.Fatal(err)
	}
	changed := bytes.Clone(good)
	changed[17] ^= 1
	for i, bad := range [][]byte{nil, changed, good[:len(good)-1], binary.BigEndian.AppendUint32(nil, maxMessage+1)} {
		if _, err := receive(bytes.NewReader(bad), key, "r1"); err == nil {
			t.Fatal(i)
		}
	}
	if _, err := receive(bytes.NewReader(good), key, "r2"); err != api.Denied {
		t.Fatal("response reused", err)
	}
	key[9] ^= 1
	if _, err := receive(bytes.NewReader(good), key, "r1"); err != api.Denied {
		t.Fatal("wrong launch", err)
	}
}

func TestDisabled(t *testing.T) {
	var s Supervisor
	if _, err := s.call(t.Context(), scope{}, api.Request{}); err != api.Denied || s.worker != nil {
		t.Fatal("unverified launch", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}
