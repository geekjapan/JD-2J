// Package download transfers user-selected HTTP resources into a private download directory.
package download

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/geekjapan/JD-2J/internal/filename"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

var (
	ErrName      = errors.New("unsafe name or storage path")
	ErrCollision = errors.New("destination already exists")
	ErrIntegrity = errors.New("content verification failed")
	ErrTransfer  = errors.New("transfer interrupted")
	ErrConnect   = errors.New("source connection rejected")
	ErrProtocol  = errors.New("unexpected response")
	ErrChanged   = errors.New("representation changed")
	ErrDisk      = errors.New("local storage failed")
	ErrState     = errors.New("invalid job state")
	ErrBusy      = errors.New("worker already active")
	ErrVersion   = errors.New("this queue was saved by a newer JD-2J, use that version or restore the backup made before the update")
)

// Reason classifies a stored failure for clients. Every release has stored these texts,
// so queues written by older ones need no migration. Anything unknown is a plain transfer failure.
func Reason(failure string) string {
	switch failure {
	case "":
		return ""
	case api.Expired.Error():
		return "expired"
	case ErrCollision.Error():
		return "collision"
	case ErrIntegrity.Error():
		return "integrity"
	case ErrTransfer.Error():
		return "unavailable"
	}
	var status int
	if _, err := fmt.Sscanf(failure, "HTTP %d", &status); err == nil && failure == fmt.Sprintf("HTTP %d", status) && retryStatus(status) {
		return "unavailable"
	}
	return "transfer"
}

// UnsafeDir tells why a download directory or its private data was refused. It matches ErrName.
type UnsafeDir struct {
	Path    string
	Problem string // missing, file, link, owner, shared (others may write) or exposed (others may access private data)
	Who     string // who owns or may change it, for owner and shared
}

func (u *UnsafeDir) Error() string { return ErrName.Error() }
func (u *UnsafeDir) Unwrap() error { return ErrName }

// at names the refused path on a problem from checkPath.
func at(path string, err error) error {
	var u *UnsafeDir
	if errors.As(err, &u) && u.Path == "" {
		u.Path = path
	}
	return err
}

const privateDir = ".jd2j"

type storage struct {
	root *os.Root
	dir  string
}

func openStorage(dir string, fresh bool) (*storage, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, ErrName
	}
	info, err := os.Lstat(abs)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, &UnsafeDir{Path: abs, Problem: "missing"}
	case err != nil:
		return nil, ErrName
	// Windows reports a junction or another reparse point that is not a symbolic link as irregular.
	case info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0:
		return nil, &UnsafeDir{Path: abs, Problem: "link"}
	case !info.IsDir():
		return nil, &UnsafeDir{Path: abs, Problem: "file"}
	}
	if err = checkPath(abs, info, false); err != nil {
		return nil, at(abs, err)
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
	if e := mkdirPrivate(root, abs); e != nil {
		if !errors.Is(e, fs.ErrExist) {
			return nil, ErrDisk
		}
		if fresh {
			return nil, ErrCollision
		}
	}
	meta, e := root.Lstat(privateDir)
	if e != nil || !meta.IsDir() {
		return nil, ErrName
	}
	if e = checkPath(filepath.Join(abs, privateDir), meta, true); e != nil {
		return nil, at(filepath.Join(abs, privateDir), e)
	}
	ok = true
	return &storage{root, abs}, nil
}

func (s *storage) free(name string) error {
	if !filename.Valid(name) {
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

// Absence is fatal for shared metadata. Losing one job's working file only invalidates that job.
func pathError(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return errors.Join(ErrDisk, fs.ErrNotExist)
	}
	return ErrDisk
}

func stageError(err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ErrIntegrity
	case errors.Is(err, ErrName):
		return ErrName
	default:
		return ErrDisk
	}
}

func (s *storage) openStage(id string, write bool) (*os.File, error) {
	if !filename.Valid(id) {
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
			return nil, stageError(err)
		}
		keepAtime(f)
		return f, nil
	}
	if err != nil {
		return nil, stageError(err)
	}
	if !info.Mode().IsRegular() {
		return nil, ErrName
	}
	if err = checkPath(filepath.Join(s.dir, path), info, true); err != nil {
		return nil, stageError(err)
	}
	flags := os.O_RDONLY
	if write {
		flags = os.O_RDWR
	}
	f, err := s.root.OpenFile(path, flags, 0)
	if err != nil {
		return nil, stageError(err)
	}
	actual, err := f.Stat()
	if err != nil {
		err = ErrDisk
	} else if !os.SameFile(info, actual) {
		err = ErrName
	} else if write {
		err = checkLinks(f, actual)
	}
	if err != nil {
		f.Close()
		return nil, stageError(err)
	}
	return f, nil
}

func (s *storage) checkFile(f *os.File, path string) error {
	actual, err := f.Stat()
	named, ne := s.root.Lstat(path)
	if err != nil {
		return ErrDisk
	}
	if ne != nil {
		return pathError(ne)
	}
	if !actual.Mode().IsRegular() || !os.SameFile(actual, named) {
		return ErrName
	}
	if err := checkLinks(f, actual); err != nil {
		return err
	}
	return checkPath(filepath.Join(s.dir, path), named, true)
}

func checkLinks(f *os.File, info os.FileInfo) error {
	n, err := linkCount(f, info)
	if err == nil && n != 1 {
		err = ErrName
	}
	return err
}

// namedLink checks a file that was looked up by name. No link at all means that it was removed between the lookup
// and the reading of its status, as SQLite does with its log and journal. A second name leaves two or more.
func namedLink(f *os.File, info os.FileInfo) error {
	if n, err := linkCount(f, info); err == nil && n == 0 {
		return fs.ErrNotExist
	}
	return checkLinks(f, info)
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
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return "", ErrIntegrity
			}
			return "", ErrDisk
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
	if !filename.Valid(name) || sum == "" {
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
		return stageError(err)
	}
	pinned, pe := s.root.Lstat(pin)
	same := pe == nil && pinned.Mode().IsRegular() && os.SameFile(expected, pinned)
	if err == nil || same {
		defer func() {
			if err := s.root.Remove(pin); err != nil && !errors.Is(err, fs.ErrNotExist) {
				result = ErrDisk
			}
		}()
	}
	if pe != nil {
		return stageError(pe)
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
		return stageError(err)
	}
	final, err := s.root.Lstat(name)
	if err != nil {
		return stageError(err)
	}
	if !final.Mode().IsRegular() || !os.SameFile(expected, final) {
		return ErrCollision
	}
	return syncDestination(s.root)
}
