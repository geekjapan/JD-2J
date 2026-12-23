package download

import (
	"os"

	"golang.org/x/sys/unix"
)

const noAtime = 0x80 // FS_NOATIME_FL

// skipAtime stops reads of new files in the private directory from updating their access time. With relatime every
// read that follows a write does so, and on ext4 the update waits for the journal commit of any fsync under way.
// A file system without this attribute only loses the speed.
func skipAtime(root *os.Root) {
	dir, err := root.Open(privateDir)
	if err != nil {
		return
	}
	defer dir.Close()
	setAttribute(dir, noAtime)
}

// keepAtime removes the inherited attribute from a new working file, which later becomes the user's file.
func keepAtime(f *os.File) { setAttribute(f, 0) }

func setAttribute(f *os.File, value int) {
	flags, err := unix.IoctlGetInt(int(f.Fd()), unix.FS_IOC_GETFLAGS)
	if err == nil && flags&noAtime != value {
		_ = unix.IoctlSetPointerInt(int(f.Fd()), unix.FS_IOC_SETFLAGS, flags&^noAtime|value)
	}
}
