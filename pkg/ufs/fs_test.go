package ufs

import (
	"bytes"
	"fmt"
	"math/rand"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/mvslovers/ufsd-utils/v2/pkg/ebcdic"
)

// These tests run against both formats through the FS interface.

var formats = []struct {
	name string
	opts CreateOptions
}{
	{"format1", CreateOptions{Format: Format1, InodePct: 25}},
	{"format2", CreateOptions{Format: Format2}},
}

func newFS(t *testing.T, opts CreateOptions, size int64) FS {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.img")
	fs, err := CreateImage(path, size, opts)
	if err != nil {
		t.Fatalf("CreateImage: %v", err)
	}
	t.Cleanup(func() { fs.Close() })
	return fs
}

// reopen closes the image and opens it again, to see what is on disk.
func reopen(t *testing.T, fs FS) FS {
	t.Helper()
	path := fs.Path()
	if err := fs.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := OpenFS(path, false)
	if err != nil {
		t.Fatalf("OpenFS: %v", err)
	}
	t.Cleanup(func() { out.Close() })
	return out
}

func eachFormat(t *testing.T, fn func(t *testing.T, opts CreateOptions)) {
	for _, f := range formats {
		f := f
		t.Run(f.name, func(t *testing.T) { fn(t, f.opts) })
	}
}

func names(t *testing.T, fs FS, p string) []string {
	t.Helper()
	ino, err := fs.ResolvePath(p)
	if err != nil {
		t.Fatalf("ResolvePath(%q): %v", p, err)
	}
	ents, err := fs.List(ino)
	if err != nil {
		t.Fatalf("List(%q): %v", p, err)
	}
	var out []string
	for _, e := range ents {
		if e.Name != "." && e.Name != ".." {
			out = append(out, e.Name)
		}
	}
	sort.Strings(out)
	return out
}

func readFile(t *testing.T, fs FS, p string) []byte {
	t.Helper()
	ino, err := fs.ResolvePath(p)
	if err != nil {
		t.Fatalf("ResolvePath(%q): %v", p, err)
	}
	b, err := fs.ReadFileData(ino)
	if err != nil {
		t.Fatalf("ReadFileData(%q): %v", p, err)
	}
	return b
}

func randBytes(n int, seed int64) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(seed)).Read(b)
	return b
}

// The message for a name that exists names the directory the same way in both
// formats: "/" for the root, the path for any other directory.
func TestFSAlreadyExistsNamesTheDirectory(t *testing.T) {
	eachFormat(t, func(t *testing.T, opts CreateOptions) {
		fs := newFS(t, opts, 4<<20)
		if err := fs.MkDir("/d"); err != nil {
			t.Fatal(err)
		}
		for _, dir := range []string{"", "/d"} {
			if err := fs.CreateFile(dir+"/f", []byte("x")); err != nil {
				t.Fatal(err)
			}
			if err := fs.Symlink([]byte("f"), dir+"/l"); err != nil {
				t.Fatal(err)
			}
			in := dir
			if in == "" {
				in = "/"
			}
			for _, name := range []string{"f", "l"} {
				want := fmt.Sprintf("%q already exists in %q", name, in)
				if err := fs.CreateFile(dir+"/"+name, []byte("y")); err == nil || err.Error() != want {
					t.Errorf("CreateFile %s/%s: %v, want %q", dir, name, err, want)
				}
				if err := fs.Symlink([]byte("f"), dir+"/"+name); err == nil || err.Error() != want {
					t.Errorf("Symlink %s/%s: %v, want %q", dir, name, err, want)
				}
			}
		}
		checkFS(t, fs)
	})
}

func TestFSFileSizes(t *testing.T) {
	eachFormat(t, func(t *testing.T, opts CreateOptions) {
		fs := newFS(t, opts, 40<<20)
		sizes := []int{0, 1, 100, 511, 512, 1023, 1024, 1025, 3071, 3072, 4095, 4096, 4097,
			8191, 8192, 12 * 4096, 12*4096 + 1, 13 * 4096, 100000,
			(12+1024)*4096 - 1, (12 + 1024) * 4096, (12+1024)*4096 + 1, 6 << 20}
		for i, n := range sizes {
			if err := fs.CreateFile(fmt.Sprintf("/f%d", n), randBytes(n, int64(i))); err != nil {
				t.Fatalf("CreateFile %d bytes: %v", n, err)
			}
		}
		checkFS(t, fs)
		fs = reopen(t, fs)
		for i, n := range sizes {
			if got := readFile(t, fs, fmt.Sprintf("/f%d", n)); !bytes.Equal(got, randBytes(n, int64(i))) {
				t.Errorf("file of %d bytes differs after reopen", n)
			}
		}
		checkFS(t, fs)
	})
}

func TestFSTree(t *testing.T) {
	eachFormat(t, func(t *testing.T, opts CreateOptions) {
		fs := newFS(t, opts, 4<<20)
		if err := fs.MkDirAll("/a/b/c"); err != nil {
			t.Fatal(err)
		}
		if err := fs.MkDir("/a/x"); err != nil {
			t.Fatal(err)
		}
		if err := fs.CreateFile("/a/b/c/f.txt", []byte("deep")); err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"/a", "/a/b/c/f.txt/x", "/nodir/y"} {
			if err := fs.MkDir(bad); err == nil {
				t.Errorf("MkDir(%q) succeeded", bad)
			}
		}
		if err := fs.CreateFile("/a/b/c/f.txt", nil); err == nil {
			t.Error("CreateFile over an existing file succeeded")
		}
		if err := fs.CreateFile("/a/b/c/f.txt/x", nil); err == nil {
			t.Error("CreateFile below a file succeeded")
		}
		checkFS(t, fs)

		fs = reopen(t, fs)
		if got := strings.Join(names(t, fs, "/a"), ","); got != "b,x" {
			t.Errorf("/a holds %q", got)
		}
		if string(readFile(t, fs, "/a/b/c/f.txt")) != "deep" {
			t.Error("deep file differs")
		}
		up, err := fs.ResolvePath("/a/b/c/../../x")
		if err != nil {
			t.Fatal(err)
		}
		if x, _ := fs.ResolvePath("/a/x"); up != x {
			t.Errorf("/a/b/c/../../x is inode %d, /a/x is %d", up, x)
		}
		st, _ := fs.Stat(up)
		if !st.IsDir() || st.NLink != 2 {
			t.Errorf("/a/x: mode %o nlink %d", st.Mode, st.NLink)
		}
		a, _ := fs.ResolvePath("/a")
		if st, _ := fs.Stat(a); st.NLink != 4 {
			t.Errorf("/a link count %d, want 4", st.NLink)
		}
	})
}

func TestFSRemove(t *testing.T) {
	eachFormat(t, func(t *testing.T, opts CreateOptions) {
		fs := newFS(t, opts, 20<<20)
		free0 := freeCount(fs)
		fs.MkDir("/d")
		fs.MkDir("/d/sub")
		fs.CreateFile("/d/big", randBytes(5<<20, 1))
		fs.CreateFile("/d/small", []byte("x"))
		fs.CreateFile("/d/sub/mid", randBytes(70000, 2))
		fs.Symlink(ebcdic.Encode("small", 0), "/d/link")
		checkFS(t, fs)

		if err := fs.RemoveDir("/d"); err == nil {
			t.Error("RemoveDir of a non-empty directory succeeded")
		}
		if err := fs.Remove("/d"); err == nil {
			t.Error("Remove of a directory succeeded")
		}
		if err := fs.RemoveDir("/d/small"); err == nil {
			t.Error("RemoveDir of a file succeeded")
		}
		if err := fs.Remove("/"); err == nil {
			t.Error("Remove of the root succeeded")
		}
		if err := fs.RemoveAll("/"); err == nil {
			t.Error("RemoveAll of the root succeeded")
		}
		if err := fs.Remove("/d/big"); err != nil {
			t.Fatal(err)
		}
		if err := fs.Remove("/d/link"); err != nil {
			t.Fatal(err)
		}
		checkFS(t, fs)
		if err := fs.RemoveAll("/d"); err != nil {
			t.Fatal(err)
		}
		if got := names(t, fs, "/"); len(got) != 0 {
			t.Errorf("root still holds %v", got)
		}
		if got := freeCount(fs); got != free0 {
			t.Errorf("free space after removal %d, before %d", got, free0)
		}
		checkFS(t, fs)
	})
}

// freeCount is the free space in the units of the format, in bytes.
func freeCount(fs FS) uint64 {
	switch v := fs.(type) {
	case *Image:
		return uint64(v.SB().TotalFreeBlock) * uint64(v.BlkSize())
	case *Image2:
		g := v.Geometry()
		return g.FreeBlocks*uint64(g.BlockSize) + g.FreeFrags*uint64(g.FragSize)
	}
	return 0
}

func TestFSSymlink(t *testing.T) {
	eachFormat(t, func(t *testing.T, opts CreateOptions) {
		fs := newFS(t, opts, 4<<20)
		fs.MkDir("/d")
		targets := map[string]string{
			"short":    "x",
			"relative": "../a/b",
			"len59":    strings.Repeat("p", 59),
			"len60":    strings.Repeat("q", 60),
			"len61":    strings.Repeat("r", 61),
			"len253":   strings.Repeat("s", 253),
		}
		for name, tgt := range targets {
			if err := fs.Symlink(ebcdic.Encode(tgt, 0), "/d/"+name); err != nil {
				t.Fatalf("Symlink %s: %v", name, err)
			}
		}
		if err := fs.Symlink(ebcdic.Encode(strings.Repeat("t", 254), 0), "/d/toolong"); err == nil {
			t.Error("a target of 254 bytes was accepted")
		}
		if err := fs.Symlink(nil, "/d/empty"); err == nil {
			t.Error("an empty target was accepted")
		}
		if err := fs.Symlink([]byte{0xC1}, "/d/short"); err == nil {
			t.Error("an existing name was accepted")
		}
		checkFS(t, fs)
		fs = reopen(t, fs)
		for name, tgt := range targets {
			ino, err := fs.ResolvePath("/d/" + name)
			if err != nil {
				t.Fatal(err)
			}
			st, _ := fs.Stat(ino)
			if !st.IsSymlink() || st.Size != uint64(len(tgt)) || st.Mode&0777 != 0777 {
				t.Errorf("%s: mode %o size %d", name, st.Mode, st.Size)
			}
			got, err := fs.ReadLink(ino)
			if err != nil || ebcdic.Decode(got) != tgt {
				t.Errorf("%s: target %q, %v", name, ebcdic.Decode(got), err)
			}
			if _, err := fs.ReadFileData(ino); err == nil {
				t.Errorf("%s: ReadFileData of a link succeeded", name)
			}
		}
		f, _ := fs.ResolvePath("/d")
		if _, err := fs.ReadLink(f); err == nil {
			t.Error("ReadLink of a directory succeeded")
		}
		for name := range targets {
			if err := fs.Remove("/d/" + name); err != nil {
				t.Fatal(err)
			}
		}
		checkFS(t, fs)
	})
}

func TestFSBigDirectory(t *testing.T) {
	eachFormat(t, func(t *testing.T, opts CreateOptions) {
		fs := newFS(t, opts, 16<<20)
		const n = 700
		name := func(i int) string {
			s := fmt.Sprintf("entry-%04d", i)
			if i%7 == 0 {
				s += strings.Repeat("n", 40) // up to 50 characters, within format 1's 59
			}
			return s
		}
		for i := 0; i < n; i++ {
			if err := fs.CreateFile("/"+name(i), []byte{byte(i), byte(i >> 8)}); err != nil {
				t.Fatalf("CreateFile %d: %v", i, err)
			}
		}
		checkFS(t, fs)
		fs = reopen(t, fs)
		if got := len(names(t, fs, "/")); got != n {
			t.Fatalf("root holds %d entries, want %d", got, n)
		}
		for _, i := range []int{0, 1, 7, 255, 256, 511, n - 1} {
			if got := readFile(t, fs, "/"+name(i)); !bytes.Equal(got, []byte{byte(i), byte(i >> 8)}) {
				t.Errorf("entry %d reads %v", i, got)
			}
		}
		// remove every other one, then add again: space of removed entries is reused
		for i := 0; i < n; i += 2 {
			if err := fs.Remove("/" + name(i)); err != nil {
				t.Fatal(err)
			}
		}
		for i := 0; i < n; i += 2 {
			if err := fs.CreateFile("/"+name(i), []byte{1}); err != nil {
				t.Fatal(err)
			}
		}
		if got := len(names(t, fs, "/")); got != n {
			t.Errorf("after churn the root holds %d entries, want %d", got, n)
		}
		checkFS(t, fs)
	})
}

func TestFSRename(t *testing.T) {
	eachFormat(t, func(t *testing.T, opts CreateOptions) {
		fs := newFS(t, opts, 4<<20)
		nlink := func(p string) uint32 {
			ino, err := fs.ResolvePath(p)
			if err != nil {
				t.Fatal(err)
			}
			st, _ := fs.Stat(ino)
			return st.NLink
		}
		fs.MkDir("/a")
		fs.MkDir("/b")
		fs.MkDir("/a/sub")
		fs.CreateFile("/a/f", []byte("one"))
		fs.CreateFile("/b/g", randBytes(9000, 3))

		if err := fs.Rename("/a/f", "/a/f2"); err != nil {
			t.Fatalf("rename file: %v", err)
		}
		if _, err := fs.ResolvePath("/a/f"); err == nil {
			t.Error("old name still resolves")
		}
		if string(readFile(t, fs, "/a/f2")) != "one" {
			t.Error("data differs after rename")
		}
		free := freeCount(fs)
		if err := fs.Rename("/a/f2", "/b/g"); err != nil {
			t.Fatalf("replace file: %v", err)
		}
		if string(readFile(t, fs, "/b/g")) != "one" {
			t.Error("replaced file has the wrong data")
		}
		if got := freeCount(fs); got <= free {
			t.Errorf("replacing a file freed nothing: %d then %d", free, got)
		}
		checkFS(t, fs)

		if err := fs.Rename("/a/sub", "/b/sub"); err != nil {
			t.Fatalf("rename dir: %v", err)
		}
		sub, _ := fs.ResolvePath("/b/sub")
		b, _ := fs.ResolvePath("/b")
		if up, err := fs.ResolvePath("/b/sub/.."); err != nil || up != b {
			t.Errorf("/b/sub/.. = %d, %v; want %d", up, err, b)
		}
		if nlink("/a") != 2 || nlink("/b") != 3 {
			t.Errorf("link counts: /a %d /b %d", nlink("/a"), nlink("/b"))
		}
		_ = sub
		checkFS(t, fs)

		for _, c := range [][2]string{
			{"/b", "/b/sub/x"}, {"/b/sub", "/b/g"}, {"/b/g", "/a"}, {"/missing", "/z"},
			{"/", "/z"}, {"/a", "/b/g/x"},
		} {
			if err := fs.Rename(c[0], c[1]); err == nil {
				t.Errorf("Rename(%q, %q) succeeded", c[0], c[1])
			}
		}
		fs.CreateFile("/b/sub/inner", nil)
		if err := fs.Rename("/a", "/b/sub"); err == nil {
			t.Error("directory over a non-empty directory succeeded")
		}
		fs.MkDir("/e")
		if err := fs.Rename("/a", "/e"); err != nil {
			t.Fatalf("directory over an empty directory: %v", err)
		}
		if err := fs.Rename("/e", "/e"); err != nil {
			t.Errorf("rename to itself: %v", err)
		}
		checkFS(t, fs)
	})
}

func TestFSDirectoryLinkCounts(t *testing.T) {
	eachFormat(t, func(t *testing.T, opts CreateOptions) {
		fs := newFS(t, opts, 2<<20)
		nlink := func(p string) uint32 {
			ino, err := fs.ResolvePath(p)
			if err != nil {
				t.Fatal(err)
			}
			st, _ := fs.Stat(ino)
			return st.NLink
		}
		fs.MkDir("/a")
		fs.MkDir("/a/b")
		fs.MkDir("/c")
		if nlink("/") != 4 || nlink("/a") != 3 || nlink("/a/b") != 2 {
			t.Errorf("after mkdir: / %d, /a %d, /a/b %d", nlink("/"), nlink("/a"), nlink("/a/b"))
		}
		fs.RemoveDir("/c")
		if nlink("/") != 3 {
			t.Errorf("after rmdir: / %d", nlink("/"))
		}
		fs.RemoveAll("/a")
		if nlink("/") != 2 {
			t.Errorf("after rm -r: / %d", nlink("/"))
		}
		checkFS(t, fs)
	})
}

func TestFSNoSpace(t *testing.T) {
	eachFormat(t, func(t *testing.T, opts CreateOptions) {
		fs := newFS(t, opts, 1<<20)
		before := freeCount(fs)
		if err := fs.CreateFile("/huge", make([]byte, 2<<20)); err == nil {
			t.Fatal("a file larger than the image was written")
		}
		if names := names(t, fs, "/"); len(names) != 0 {
			t.Errorf("a failed write left %v behind", names)
		}
		if got := freeCount(fs); got != before {
			t.Errorf("a failed write changed the free space from %d to %d", before, got)
		}
		checkFS(t, fs)
		// fill it up with small files until it says no
		var i int
		for ; i < 100000; i++ {
			if err := fs.CreateFile(fmt.Sprintf("/f%d", i), make([]byte, 3000)); err != nil {
				break
			}
		}
		if i == 0 || i == 100000 {
			t.Fatalf("filled the image with %d files", i)
		}
		checkFS(t, fs)
		if err := fs.Remove("/f0"); err != nil {
			t.Fatal(err)
		}
		if err := fs.CreateFile("/again", make([]byte, 3000)); err != nil {
			t.Errorf("no room after a file was removed: %v", err)
		}
		checkFS(t, fs)
	})
}
