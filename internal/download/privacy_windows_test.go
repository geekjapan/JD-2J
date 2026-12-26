package download

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestMissingStageACL(t *testing.T) {
	dir := private(t)
	name := filepath.Join(dir, "gone.part")
	if err := os.WriteFile(name, nil, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	err = checkPath(name, info, true)
	if !errors.Is(err, ErrDisk) || stageError(err) != ErrIntegrity {
		t.Fatal("lost path classification", err)
	}
}

func TestJunctionNamedAsLink(t *testing.T) {
	target := private(t)
	link := filepath.Join(private(t), "junction")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Skip("mklink /J unavailable:", err, string(out))
	}
	_, err := Open(link, Options{})
	var refused *UnsafeDir
	if !errors.As(err, &refused) || refused.Problem != "link" || refused.Path != link {
		t.Fatalf("a junction is refused as %+v: %v", refused, err)
	}
}

func TestJournalInspectionNeedsNoFileData(t *testing.T) {
	dir := private(t)
	s, err := openStorage(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.root.Close()
	file := "queue.db-journal"
	path, err := windows.UTF16PtrFromString(filepath.Join(dir, privateDir, file))
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(path, windows.GENERIC_WRITE, 0, nil, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if err = s.checkPrivate(file); err != nil {
		t.Fatal(err)
	}
}

func TestTrustedOwnerRights(t *testing.T) {
	path := filepath.Join(private(t), "owned")
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;OW)")
	if err != nil {
		t.Fatal(err)
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	if err = windows.CreateDirectory(p, &sa); err != nil {
		t.Fatal(err)
	}
	e, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	e.Close()
}

func TestPrivateAccessList(t *testing.T) {
	dir := private(t)
	path := filepath.Join(dir, privateDir)
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	if err = windows.CreateDirectory(p, &sa); err != nil {
		t.Fatal(err)
	}
	_, err = Open(dir, Options{})
	var refused *UnsafeDir
	if !errors.As(err, &refused) || !errors.Is(err, ErrName) {
		t.Fatalf("world-writable metadata directory allowed: %v", err)
	}
	if refused.Problem != "exposed" || refused.Path != path || refused.Who == "" {
		t.Fatalf("the refusal does not say who can change %s: %+v", path, refused)
	}
	absent(t, filepath.Join(path, "queue.db"))
	safe := private(t)
	e, err := Open(safe, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for _, file := range []string{privateDir, filepath.Join(privateDir, "queue.db")} {
		name := filepath.Join(safe, file)
		stat, err := os.Lstat(name)
		if err != nil || checkPath(name, stat, true) != nil {
			t.Fatal("missing private ACL", err)
		}
	}
}
