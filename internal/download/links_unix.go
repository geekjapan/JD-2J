//go:build linux || darwin

package download

import (
	"errors"
	"os"
	"syscall"
)

func mkdirPrivate(root *os.Root, _ string) error { return root.Mkdir(privateDir, 0700) }
func checkPath(_ string, info os.FileInfo, private bool) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	mask := os.FileMode(0022)
	if private {
		mask = 0077
	}
	switch {
	case !ok:
		return ErrName
	case st.Uid != uint32(os.Geteuid()):
		return &UnsafeDir{Problem: "owner", Who: "another user"}
	case info.Mode().Perm()&mask != 0 && private:
		return &UnsafeDir{Problem: "exposed", Who: "the group or other users"}
	case info.Mode().Perm()&mask != 0:
		return &UnsafeDir{Problem: "shared", Who: "the group or other users"}
	}
	return nil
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
	if !info.Mode().IsRegular() {
		return ErrName
	}
	if err := checkPath(name, info, true); err != nil {
		return err
	}
	return namedLink(nil, info)
}

func linkCount(_ *os.File, info os.FileInfo) (uint64, error) {
	s, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, ErrName
	}
	return uint64(s.Nlink), nil
}
func lockFile(f *os.File, wait bool) error {
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	for {
		err := syscall.Flock(int(f.Fd()), how)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return ErrBusy
		}
		if err != syscall.EINTR {
			return err
		}
	}
}
