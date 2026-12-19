//go:build linux || darwin

package download

import (
	"errors"
	"os"
	"syscall"
)

func mkdirPrivate(root *os.Root, _ string) error { return root.Mkdir(privateDir, 0700) }
func trustedPath(_ string, info os.FileInfo, private bool) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != uint32(os.Geteuid()) {
		return false
	}
	if private {
		return info.Mode().Perm()&0077 == 0
	}
	return info.Mode().Perm()&0022 == 0
}

func syncDestination(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return ErrDisk
	}
	defer dir.Close()
	if dir.Sync() != nil {
		return ErrDisk
	}
	return nil
}

// Closing a separate descriptor for a live SQLite DB can release process-wide POSIX locks.
func (s *storage) privateFile(name string) error {
	info, err := s.root.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || !trustedPath(name, info, true) || !singleLink(nil, info) {
		return ErrName
	}
	return nil
}

func singleLink(_ *os.File, info os.FileInfo) bool {
	s, ok := info.Sys().(*syscall.Stat_t)
	return ok && s.Nlink == 1
}
func lockFile(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return ErrBusy
	}
	return err
}
