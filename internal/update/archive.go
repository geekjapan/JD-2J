package update

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

var archiveName = regexp.MustCompile(`^jd2j-(darwin|linux|windows)-(amd64|arm64)\.zip$`)

// VerifyArchive uses an independently trusted key and executable, before unpacking.
func VerifyArchive(key ed25519.PublicKey, path string) error {
	name := filepath.Base(path)
	if len(key) != ed25519.PublicKeySize || !archiveName.MatchString(name) {
		return api.Invalid
	}
	check := func(path string, n int) ([]byte, error) {
		f, err := os.Open(path)
		if err != nil {
			return nil, api.Unavailable
		}
		defer f.Close()
		b, err := io.ReadAll(io.LimitReader(f, int64(n+1)))
		if err != nil || len(b) != n {
			return nil, api.Invalid
		}
		return b, nil
	}
	receipt, err := check(path+".sha256", 64+2+len(name)+1)
	if err != nil {
		return err
	}
	sig, err := check(path+".sha256.sig", ed25519.SignatureSize)
	if err != nil {
		return err
	}
	if !ed25519.Verify(key, append([]byte("JD-2J archive v1\n"), receipt...), sig) {
		return api.Denied
	}
	f, err := os.Open(path)
	if err != nil {
		return api.Unavailable
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return api.Unavailable
	}
	if !bytes.Equal(receipt, fmt.Appendf(nil, "%x  %s\n", h.Sum(nil), name)) {
		return api.Denied
	}
	return nil
}
