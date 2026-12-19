// Package download transfers user-selected HTTP resources into a private download directory.
package download

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	ErrName      = errors.New("unsafe name or storage path")
	ErrCollision = errors.New("destination already exists")
	ErrIntegrity = errors.New("content verification failed")
	ErrTransfer  = errors.New("transfer interrupted")
	ErrProtocol  = errors.New("unexpected response")
	ErrChanged   = errors.New("representation changed")
	ErrDisk      = errors.New("local storage failed")
	ErrState     = errors.New("invalid job state")
	ErrBusy      = errors.New("worker already active")
)

const privateDir = ".jd2j"

func validName(s string) bool {
	if !utf8.ValidString(s) || len(s) == 0 || len(s) > 240 || strings.HasPrefix(s, ".") || strings.Trim(s, " .") != s ||
		strings.ContainsAny(s, "<>:\"/\\|?*") || strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf) }) != -1 {
		return false
	}
	stem, _, _ := strings.Cut(strings.ToUpper(s), ".")
	stem = strings.TrimRight(stem, " ")
	switch stem {
	case "CON", "PRN", "NUL", "AUX", "CONIN$", "CONOUT$":
		return false
	}
	for _, base := range []string{"COM", "LPT"} {
		if suffix, ok := strings.CutPrefix(stem, base); ok && utf8.RuneCountInString(suffix) == 1 && strings.Contains("0123456789¹²³", suffix) {
			return false
		}
	}
	return true
}

type storage struct {
	root *os.Root
	dir  string
}

func openStorage(dir string) (*storage, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, ErrName
	}
	info, err := os.Lstat(abs)
	if err != nil || !info.IsDir() || !trustedPath(abs, info, false) {
		return nil, ErrName
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return nil, ErrName
	}
	ok := false
	defer func() {
		if !ok {
			root.Close()
		}
	}()
	if here, e := root.Stat("."); e != nil || !os.SameFile(info, here) {
		return nil, ErrName
	}
	if e := mkdirPrivate(root, abs); e != nil && !errors.Is(e, fs.ErrExist) {
		return nil, ErrDisk
	}
	meta, e := root.Lstat(privateDir)
	if e != nil || !meta.IsDir() || !trustedPath(filepath.Join(abs, privateDir), meta, true) {
		return nil, ErrName
	}
	ok = true
	return &storage{root, abs}, nil
}

func (s *storage) free(name string) error {
	if !validName(name) {
		return ErrName
	}
	if _, e := s.root.Lstat(name); errors.Is(e, fs.ErrNotExist) {
		return nil
	} else if e != nil {
		return ErrDisk
	}
	return ErrCollision
}

func stageName(id string) string { return filepath.Join(privateDir, id+".part") }

func (s *storage) openStage(id string, write bool) (*os.File, error) {
	if !validName(id) {
		return nil, ErrName
	}
	path := stageName(id)
	info, err := s.root.Lstat(path)
	if write && errors.Is(err, fs.ErrNotExist) {
		f, e := s.root.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return nil, ErrDisk
		}
		if err := s.checkFile(f, path); err != nil {
			f.Close()
			return nil, err
		}
		return f, nil
	}
	if err != nil || !info.Mode().IsRegular() || !trustedPath(filepath.Join(s.dir, path), info, true) {
		return nil, ErrName
	}
	flags := os.O_RDONLY
	if write {
		flags = os.O_RDWR
	}
	f, err := s.root.OpenFile(path, flags, 0)
	if err != nil {
		return nil, ErrDisk
	}
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) || write && !singleLink(f, actual) {
		f.Close()
		return nil, ErrName
	}
	return f, nil
}

func (s *storage) checkFile(f *os.File, path string) error {
	actual, err := f.Stat()
	named, ne := s.root.Lstat(path)
	if err != nil || ne != nil || !actual.Mode().IsRegular() || !os.SameFile(actual, named) || !singleLink(f, actual) || !trustedPath(filepath.Join(s.dir, path), named, true) {
		return ErrName
	}
	return nil
}

func digest(ctx context.Context, f io.ReaderAt, off, length int64) (string, error) {
	r := io.NewSectionReader(f, off, length)
	h := sha256.New()
	for length > 0 {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := io.CopyN(h, r, min(length, 1<<20))
		if err != nil {
			return "", ErrIntegrity
		}
		length -= n
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func verify(ctx context.Context, f *os.File, size int64, expected string) (string, error) {
	info, e := f.Stat()
	if e != nil {
		return "", ErrDisk
	}
	if !info.Mode().IsRegular() || info.Size() != size {
		return "", ErrIntegrity
	}
	sum, e := digest(ctx, f, 0, size)
	if e != nil {
		return "", e
	}
	if expected != "" && sum != expected {
		return "", ErrIntegrity
	}
	return sum, nil
}

func (s *Engine) publish(ctx context.Context, id, name string, size int64, sum string) (result error) {
	if !validName(name) || sum == "" {
		return ErrName
	}
	f, err := s.openStage(id, false)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err = verify(ctx, f, size, sum); err != nil {
		return err
	}
	expected, err := f.Stat()
	if err != nil {
		return ErrDisk
	}
	if err = s.point("before-pin"); err != nil {
		return err
	}
	// Pin the open, verified inode under the worker's private name before exposing it.
	pin := stageName(id) + ".verified"
	err = s.root.Link(stageName(id), pin)
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return ErrDisk
	}
	pinned, pe := s.root.Lstat(pin)
	same := pe == nil && pinned.Mode().IsRegular() && os.SameFile(expected, pinned)
	if err == nil || same {
		defer func() {
			if s.root.Remove(pin) != nil && result == nil {
				result = ErrDisk
			}
		}()
	}
	if !same {
		return ErrName
	}
	if err = s.point("after-pin"); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	// Only a surviving hard link proves this publication belongs to the interrupted job.
	if err = s.root.Link(pin, name); err != nil && !errors.Is(err, fs.ErrExist) {
		return ErrDisk
	}
	final, err := s.root.Lstat(name)
	if err != nil || !final.Mode().IsRegular() || !os.SameFile(expected, final) {
		return ErrCollision
	}
	return syncDestination(s.root)
}
