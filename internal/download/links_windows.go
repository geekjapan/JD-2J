package download

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func mkdirPrivate(_ *os.Root, dir string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(filepath.Join(dir, privateDir))
	if err != nil {
		return err
	}
	return windows.CreateDirectory(p, &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd})
}

func checkPath(path string, info os.FileInfo, private bool) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return pathError(err)
	}
	return checkACL(sd, info, private)
}

func checkACL(sd *windows.SECURITY_DESCRIPTOR, info os.FileInfo, private bool) error {
	attrs, ok := info.Sys().(*syscall.Win32FileAttributeData)
	if !ok {
		return ErrName
	}
	if attrs.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return &UnsafeDir{Problem: "link"}
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return ErrDisk
	}
	trusted := func(s *windows.SID) bool {
		return s.Equals(user.User.Sid) || s.IsWellKnown(windows.WinLocalSystemSid) || s.IsWellKnown(windows.WinBuiltinAdministratorsSid)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return ErrDisk
	}
	if owner == nil {
		return ErrName
	}
	if !trusted(owner) {
		return &UnsafeDir{Problem: "owner", Who: account(owner)}
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return ErrDisk
	}
	if dacl == nil {
		return ErrName
	}
	const deleteChild = 0x40
	const writes = windows.GENERIC_ALL | windows.GENERIC_WRITE | windows.WRITE_DAC | windows.WRITE_OWNER | windows.DELETE | windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_ATTRIBUTES | windows.FILE_WRITE_EA | deleteChild
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(dacl, i, &ace) != nil {
			return ErrDisk
		}
		if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE || ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return ErrName
		}
		who := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if (private || ace.Mask&writes != 0) && !trusted(who) && !who.IsWellKnown(windows.WinCreatorOwnerRightsSid) {
			problem := "shared"
			if private {
				problem = "exposed"
			}
			return &UnsafeDir{Problem: problem, Who: account(who)}
		}
	}
	return nil
}

// account names a SID as DOMAIN\name, or as its string form when it has no name.
func account(s *windows.SID) string {
	name, domain, _, err := s.LookupAccount("")
	switch {
	case err != nil:
		return s.String()
	case domain == "":
		return name
	}
	return domain + `\` + name
}

// Windows does not expose directory fsync. Reconcile process interruption by file identity.
func syncDestination(*os.Root) error { return nil }

func (s *storage) privateFile(name string) error {
	path := filepath.Join(s.dir, name)
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	// Read ACL, type and link count from one handle without requesting file data.
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES|windows.READ_CONTROL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return ErrName
	}
	if err := checkACL(sd, info, true); err != nil {
		return err
	}
	return namedLink(f, info)
}

func linkCount(f *os.File, _ os.FileInfo) (uint64, error) {
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info) != nil {
		return 0, ErrDisk
	}
	return uint64(info.NumberOfLinks), nil
}
func lockFile(f *os.File, wait bool) error {
	flags := uint32(windows.LOCKFILE_EXCLUSIVE_LOCK)
	if !wait {
		flags |= windows.LOCKFILE_FAIL_IMMEDIATELY
	}
	err := windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &windows.Overlapped{})
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return ErrBusy
	}
	return err
}
