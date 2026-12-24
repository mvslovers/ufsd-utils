package ufs

import (
	"bytes"
	"strings"
	"testing"

	"github.com/mvslovers/ufsd-utils/v2/pkg/ebcdic"
)

func TestSymlinkRoundTrip(t *testing.T) {
	img, path := tempImage(t, 1024*1024, 4096)
	free0 := img.SB().TotalFreeBlock
	target := ebcdic.Encode("../etc/passwd", 0)
	if err := img.MkDir("/d"); err != nil {
		t.Fatal(err)
	}
	if err := img.Symlink(target, "/d/link"); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	img.Close()

	img, err := Open(path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer img.Close()
	ino, err := img.ResolvePath("/d/link")
	if err != nil {
		t.Fatal(err)
	}
	di, _ := img.ReadInode(ino)
	if di.Mode != 0xA1FF || di.NLink != 1 || di.FileSize != uint32(len(target)) {
		t.Errorf("inode: mode %04X nlink %d size %d", di.Mode, di.NLink, di.FileSize)
	}
	if di.Addr[0] == 0 || di.Addr[1] != 0 {
		t.Errorf("addr[0] %d addr[1] %d", di.Addr[0], di.Addr[1])
	}
	got, err := img.ReadLink(ino)
	if err != nil || !bytes.Equal(got, target) {
		t.Errorf("ReadLink = %q, %v", got, err)
	}
	if _, err := img.ReadFileData(ino); err == nil {
		t.Error("ReadFileData of a symbolic link should fail")
	}
	fsck1(t, img)

	if err := img.Remove("/d/link"); err != nil {
		t.Fatal(err)
	}
	if err := img.RemoveDir("/d"); err != nil {
		t.Fatal(err)
	}
	if img.SB().TotalFreeBlock != free0 {
		t.Errorf("free blocks %d, want %d", img.SB().TotalFreeBlock, free0)
	}
	fsck1(t, img)
}

func TestSymlinkLimits(t *testing.T) {
	img, _ := tempImage(t, 1024*1024, 4096)
	defer img.Close()
	if err := img.Symlink(nil, "/l"); err == nil {
		t.Error("empty target accepted")
	}
	if err := img.Symlink(bytes.Repeat([]byte{0xC1}, SymlinkMax+1), "/l"); err == nil {
		t.Error("target of 254 bytes accepted")
	}
	if err := img.Symlink(bytes.Repeat([]byte{0xC1}, SymlinkMax), "/l"); err != nil {
		t.Errorf("target of %d bytes: %v", SymlinkMax, err)
	}
	if err := img.Symlink([]byte{0xC1}, "/l"); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Errorf("duplicate name: %v", err)
	}
	if err := img.Symlink([]byte{0xC1}, "/nodir/l"); err == nil {
		t.Error("missing parent accepted")
	}
}

func TestDirectoryLinkCounts(t *testing.T) {
	img, _ := tempImage(t, 1024*1024, 4096)
	defer img.Close()
	nlink := func(p string) uint16 {
		t.Helper()
		ino, err := img.ResolvePath(p)
		if err != nil {
			t.Fatal(err)
		}
		di, _ := img.ReadInode(ino)
		return di.NLink
	}
	if nlink("/") != 2 {
		t.Fatalf("root nlink %d", nlink("/"))
	}
	img.MkDir("/a")
	img.MkDir("/a/b")
	img.MkDir("/c")
	if nlink("/") != 4 || nlink("/a") != 3 || nlink("/a/b") != 2 {
		t.Errorf("after mkdir: / %d, /a %d, /a/b %d", nlink("/"), nlink("/a"), nlink("/a/b"))
	}
	img.RemoveDir("/c")
	if nlink("/") != 3 {
		t.Errorf("after rmdir: / %d", nlink("/"))
	}
	img.RemoveAll("/a")
	if nlink("/") != 2 {
		t.Errorf("after rm -r: / %d", nlink("/"))
	}
}

func TestRename(t *testing.T) {
	img, _ := tempImage(t, 1024*1024, 4096)
	defer img.Close()
	nlink := func(p string) uint16 {
		ino, err := img.ResolvePath(p)
		if err != nil {
			t.Fatal(err)
		}
		di, _ := img.ReadInode(ino)
		return di.NLink
	}
	img.MkDir("/a")
	img.MkDir("/b")
	img.MkDir("/a/sub")
	img.CreateFile("/a/f", []byte("one"))
	img.CreateFile("/b/g", []byte("two"))

	// file within a directory
	if err := img.Rename("/a/f", "/a/f2"); err != nil {
		t.Fatalf("rename file: %v", err)
	}
	if _, err := img.ResolvePath("/a/f"); err == nil {
		t.Error("old name still resolves")
	}
	if ino, err := img.ResolvePath("/a/f2"); err != nil {
		t.Error(err)
	} else if d, _ := img.ReadFileData(ino); string(d) != "one" {
		t.Errorf("data %q", d)
	}

	// replace an existing file
	free := img.SB().TotalFreeBlock
	if err := img.Rename("/a/f2", "/b/g"); err != nil {
		t.Fatalf("replace file: %v", err)
	}
	if ino, _ := img.ResolvePath("/b/g"); ino == 0 {
		t.Fatal("target missing")
	} else if d, _ := img.ReadFileData(ino); string(d) != "one" {
		t.Errorf("data %q", d)
	}
	if img.SB().TotalFreeBlock != free+1 {
		t.Errorf("the replaced file's block is not free: %d, was %d", img.SB().TotalFreeBlock, free)
	}
	fsck1(t, img)

	// directory to another parent: ".." and the link counts follow
	if err := img.Rename("/a/sub", "/b/sub"); err != nil {
		t.Fatalf("rename dir: %v", err)
	}
	sub, _ := img.ResolvePath("/b/sub")
	b, _ := img.ResolvePath("/b")
	if up, err := img.ResolvePath("/b/sub/.."); err != nil || up != b {
		t.Errorf("/b/sub/.. = %d, %v; want %d", up, err, b)
	}
	if nlink("/a") != 2 || nlink("/b") != 3 {
		t.Errorf("link counts: /a %d /b %d", nlink("/a"), nlink("/b"))
	}
	_ = sub

	// refusals
	if err := img.Rename("/b", "/b/sub/x"); err == nil {
		t.Error("moved a directory below itself")
	}
	if err := img.Rename("/b/sub", "/b/g"); err == nil {
		t.Error("directory over a file")
	}
	if err := img.Rename("/b/g", "/a"); err == nil {
		t.Error("file over a directory")
	}
	img.CreateFile("/b/sub/inner", nil)
	if err := img.Rename("/a", "/b/sub"); err == nil {
		t.Error("directory over a non-empty directory")
	}
	if err := img.Rename("/a", "/b/sub/inner/x"); err == nil {
		t.Error("parent is a file")
	}
	if err := img.Rename("/missing", "/z"); err == nil {
		t.Error("missing source")
	}
	if err := img.Rename("/", "/z"); err == nil {
		t.Error("root renamed")
	}
	if err := img.Rename("/a", "/b/"+strings.Repeat("x", NameMax+1)); err == nil {
		t.Error("long name")
	}

	// directory over an empty directory
	img.MkDir("/e")
	if err := img.Rename("/a", "/e"); err != nil {
		t.Fatalf("dir over empty dir: %v", err)
	}
	fsck1(t, img)
}
