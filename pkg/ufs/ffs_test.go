package ufs

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestCreate2Layouts(t *testing.T) {
	cases := []struct {
		name         string
		size         int64
		opts         CreateOptions
		groups       uint32
		fsize, bsize uint32
	}{
		{"1 MB", 1 << 20, CreateOptions{}, 1, 1024, 4096},
		{"10 MB", 10 << 20, CreateOptions{}, 1, 1024, 4096},
		{"16 MB", 16 << 20, CreateOptions{}, 1, 1024, 4096},
		{"40 MB, three groups", 40 << 20, CreateOptions{}, 3, 1024, 4096},
		{"100 MB", 100 << 20, CreateOptions{}, 7, 1024, 4096},
		{"fragments of 512", 20 << 20, CreateOptions{FragSize: 512}, 0, 512, 4096},
		{"fragments of 2048", 20 << 20, CreateOptions{FragSize: 2048}, 0, 2048, 4096},
		{"blocks of 4096, fragments of 4096", 20 << 20, CreateOptions{FragSize: 4096}, 0, 4096, 4096},
		{"blocks of 8192", 40 << 20, CreateOptions{BlockSize: 8192}, 0, 1024, 8192},
		{"blocks of 8192, fragments of 8192", 40 << 20, CreateOptions{BlockSize: 8192, FragSize: 8192}, 0, 8192, 8192},
		{"small groups", 20 << 20, CreateOptions{GroupSize: 4 << 20}, 5, 1024, 4096},
		{"many inodes", 20 << 20, CreateOptions{BytesPerInode: 2048}, 0, 1024, 4096},
		{"few inodes", 20 << 20, CreateOptions{BytesPerInode: 65536}, 0, 1024, 4096},
		{"odd size", 33<<20 + 8192, CreateOptions{}, 0, 1024, 4096},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "x.img")
			f, err := Create2(path, c.size, c.opts)
			if err != nil {
				t.Fatal(err)
			}
			g := f.Geometry()
			if c.groups != 0 && g.Groups != c.groups {
				t.Errorf("%d groups, want %d", g.Groups, c.groups)
			}
			if g.FragSize != c.fsize || g.BlockSize != c.bsize {
				t.Errorf("block %d fragment %d, want %d and %d", g.BlockSize, g.FragSize, c.bsize, c.fsize)
			}
			// inodes 0 and 1 are never free, inode 2 is the root
			if g.Dirs != 1 || g.FreeInodes != uint64(g.Groups*g.InodesPerGroup)-3 {
				t.Errorf("%d dirs, %d free inodes of %d", g.Dirs, g.FreeInodes, g.Groups*g.InodesPerGroup)
			}
			if int64(g.Fragments*uint64(g.FragSize)) > c.size {
				t.Errorf("file system of %d bytes in an image of %d", g.Fragments*uint64(g.FragSize), c.size)
			}
			// some content, then the checks
			f.MkDir("/d")
			f.CreateFile("/d/small", []byte("abc"))
			f.CreateFile("/d/big", randBytes(300000, 5))
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			st, _ := os.Stat(path)
			if st.Size() != int64(g.Fragments*uint64(g.FragSize)) {
				t.Errorf("image file is %d bytes, file system %d", st.Size(), g.Fragments*uint64(g.FragSize))
			}
			assertDots(t, path, true)
			fsck2(t, path)
			if haveTool("fsck_ffs") {
				fsckffs(t, path)
			}
		})
	}
}

func TestCreate2Refusals(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.img")
	cases := []struct {
		name string
		size int64
		opts CreateOptions
	}{
		{"block size 512", 10 << 20, CreateOptions{BlockSize: 512}},
		{"block size 2048", 10 << 20, CreateOptions{BlockSize: 2048}},
		{"block size 16384", 10 << 20, CreateOptions{BlockSize: 16384}},
		{"block size 6000", 10 << 20, CreateOptions{BlockSize: 6000}},
		{"fragment size 256", 10 << 20, CreateOptions{FragSize: 256}},
		{"fragment size 1000", 10 << 20, CreateOptions{FragSize: 1000}},
		{"fragment size 8192 in 4096", 10 << 20, CreateOptions{FragSize: 8192}},
		{"nine fragments", 10 << 20, CreateOptions{BlockSize: 8192, FragSize: 512}},
		{"tiny", 4096, CreateOptions{}},
		{"zero", 0, CreateOptions{}},
		{"tiny group", 10 << 20, CreateOptions{GroupSize: 4096}},
	}
	for _, c := range cases {
		os.Remove(path)
		if f, err := Create2(path, c.size, c.opts); err == nil {
			f.Close()
			t.Errorf("%s: accepted", c.name)
		}
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s: left a file behind", c.name)
		}
	}
}

func TestCreateImageDefaultsToFormat2(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.img")
	fs, err := CreateImage(path, 4<<20, CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if fs.Format() != Format2 {
		t.Errorf("default format is %v", fs.Format())
	}
	fs.Close()
	if f, err := Detect(path); err != nil || f != Format2 {
		t.Errorf("Detect = %v, %v", f, err)
	}
	fs, err = CreateImage(path, 4<<20, CreateOptions{Format: Format1})
	if err != nil {
		t.Fatal(err)
	}
	fs.Close()
	if f, err := Detect(path); err != nil || f != Format1 {
		t.Errorf("Detect = %v, %v", f, err)
	}
}

func TestDetectRefusals(t *testing.T) {
	dir := t.TempDir()
	zero := filepath.Join(dir, "zero")
	os.WriteFile(zero, make([]byte, 65536), 0644)
	if _, err := Detect(zero); err == nil {
		t.Error("zeros are not an image")
	}
	short := filepath.Join(dir, "short")
	os.WriteFile(short, []byte{1, 2}, 0644)
	if _, err := Detect(short); err == nil {
		t.Error("two bytes are not an image")
	}
	if _, err := Detect(filepath.Join(dir, "missing")); err == nil {
		t.Error("a missing file is not an image")
	}
	if _, err := OpenFS(zero, true); err == nil {
		t.Error("OpenFS opened zeros")
	}
	// the same superblock in little-endian
	le := filepath.Join(dir, "le")
	data := make([]byte, 65536)
	copy(data[ffsSBOff+ffsMagicOff:], []byte{0x54, 0x19, 0x01, 0x00})
	os.WriteFile(le, data, 0644)
	if _, err := Detect(le); err == nil {
		t.Error("a little-endian image was accepted")
	}
}

func TestFormat2RootOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.img")
	f, err := Create2(path, 4<<20, CreateOptions{UID: 1234, GID: 56})
	if err != nil {
		t.Fatal(err)
	}
	f.MkDir("/d")
	f.CreateFile("/d/f", []byte("x"))
	f.Close()
	fs, _ := OpenFS(path, true)
	defer fs.Close()
	for _, p := range []string{"/", "/d", "/d/f"} {
		ino, _ := fs.ResolvePath(p)
		st, _ := fs.Stat(ino)
		if st.UID != 1234 || st.GID != 56 || st.Owner != "1234" || st.Group != "56" {
			t.Errorf("%s: owner %d/%d (%s/%s), want 1234/56", p, st.UID, st.GID, st.Owner, st.Group)
		}
	}
}

// A name is stored as EBCDIC, "." and ".." included: UFSD writes them that
// way and its path walk matches them that way. fsck_ffs wants ASCII, so the
// checks run on a copy with the dots turned (fsckffs).
func TestFormat2Names(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.img")
	f, _ := Create2(path, 4<<20, CreateOptions{})
	long := make([]byte, 255)
	for i := range long {
		long[i] = 'a' + byte(i%26)
	}
	for _, n := range []string{"hello.txt", "UPPER", "with space", "trailing ", string(long), "x"} {
		if err := f.CreateFile("/"+n, []byte(n)); err != nil {
			t.Fatalf("CreateFile(%q): %v", n, err)
		}
	}
	if err := f.CreateFile("/"+string(long)+"b", nil); err == nil {
		t.Error("a name of 256 bytes was accepted")
	}
	f.Close()
	fsck2(t, path)

	raw, _ := os.ReadFile(path)
	// root directory: its first entry is "." in EBCDIC
	g, _ := Open2(path, true)
	root, _ := g.readInode(ffsRootIno)
	rootOff := int(g.fragOff(uint64(root.DB[0])))
	if raw[rootOff+8] != 0x4B || raw[rootOff+7] != 1 {
		t.Errorf(`root's first entry: namlen %d name %02X, want "." in EBCDIC (4B)`, raw[rootOff+7], raw[rootOff+8])
	}
	assertDots(t, path, true)
	// "hello.txt" is there in EBCDIC, not in ASCII
	ino, err := g.ResolvePath("/hello.txt")
	if err != nil || ino == 0 {
		t.Fatal(err)
	}
	ebc := []byte{0x88, 0x85, 0x93, 0x93, 0x96, 0x4B, 0xA3, 0xA7, 0xA3}
	if !bytesContain(raw[rootOff:rootOff+512], ebc) || bytesContain(raw[rootOff:rootOff+512], []byte("hello.txt")) {
		t.Error("the name is not stored in EBCDIC")
	}
	for _, n := range []string{"trailing ", "with space"} {
		if _, err := g.ResolvePath("/" + n); err != nil {
			t.Errorf("%q: %v", n, err)
		}
	}
	g.Close()
}

func bytesContain(b, sub []byte) bool {
	for i := 0; i+len(sub) <= len(b); i++ {
		if string(b[i:i+len(sub)]) == string(sub) {
			return true
		}
	}
	return false
}

// Reading must not write: an image opened read-only stays as it is.
func TestFormat2ReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.img")
	f, _ := Create2(path, 4<<20, CreateOptions{})
	f.CreateFile("/a", []byte("x"))
	f.Close()
	before, _ := os.ReadFile(path)
	g, err := Open2(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.CreateFile("/b", nil); err == nil {
		t.Error("CreateFile on a read-only image succeeded")
	}
	g.Close()
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Error("a read-only open changed the image")
	}
}

// A reader that shares no code with this package, The Sleuth Kit, reads the
// files of an image written here with the same bytes.
func TestFormat2ReadByTSK(t *testing.T) {
	if !haveTool("icat") {
		t.Skip("icat (The Sleuth Kit) is not available")
	}
	path := filepath.Join(t.TempDir(), "x.img")
	f, err := Create2(path, 40<<20, CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sizes := []int{0, 1, 1000, 4097, 49153, 200000, 5 << 20}
	inos := map[uint32]int{}
	f.MkDir("/d")
	for i, n := range sizes {
		p := fmt.Sprintf("/d/f%d", n)
		if err := f.CreateFile(p, randBytes(n, int64(i))); err != nil {
			t.Fatal(err)
		}
		ino, _ := f.ResolvePath(p)
		inos[ino] = i
	}
	f.Close()
	for ino, i := range inos {
		out, code := runToolBytes(t, filepath.Dir(path), false, "icat", "-f", "ufs", filepath.Base(path), fmt.Sprint(ino))
		if code != 0 || !bytes.Equal(out, randBytes(sizes[i], int64(i))) {
			t.Errorf("icat of the file of %d bytes (inode %d): exit %d, %d bytes read, content equal: %v",
				sizes[i], ino, code, len(out), bytes.Equal(out, randBytes(sizes[i], int64(i))))
		}
	}
}

// Every directory the tool writes holds "." and ".." in EBCDIC, however the
// directory came to be: created, moved to another parent, in a tree made by
// MkDirAll. A path with ".." in it resolves, and fsck_ffs calls the image
// clean on a copy with the dots turned to ASCII.
func TestFormat2DotsAreEbcdic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.img")
	f, err := Create2(path, 4<<20, CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.MkDirAll("/web/css/deep"); err != nil {
		t.Fatal(err)
	}
	f.MkDir("/other")
	f.CreateFile("/web/index.html", []byte("<html>"))
	if err := f.Rename("/web/css", "/other/css"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	assertDots(t, path, true)
	fsck2(t, path)
	if haveTool("fsck_ffs") {
		fsckffs(t, path)
	}

	g, err := Open2(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	web, _ := g.ResolvePath("/web")
	for _, c := range []struct {
		path string
		want uint32
	}{
		{"/web/..", ffsRootIno},
		{"/web/../web", web},
		{"/other/css/..", mustResolve(t, g, "/other")},
		{"/other/css/deep/../../..", ffsRootIno},
		{"/web/./../web/index.html", mustResolve(t, g, "/web/index.html")},
	} {
		if got, err := g.ResolvePath(c.path); err != nil || got != c.want {
			t.Errorf("%s = %d, %v; want %d", c.path, got, err, c.want)
		}
	}
}

func mustResolve(t *testing.T, g *Image2, p string) uint32 {
	t.Helper()
	ino, err := g.ResolvePath(p)
	if err != nil {
		t.Fatal(err)
	}
	return ino
}

// An image written by an earlier build has ASCII dots. It stays readable;
// a write into it leaves the dots it finds alone and gives new directories
// EBCDIC dots, so such an image holds both forms until it is rewritten (by
// convert, or a copy through cp -r).
func TestFormat2AsciiDotsOfEarlierBuilds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.img")
	f, _ := Create2(path, 4<<20, CreateOptions{})
	f.MkDir("/old")
	f.Close()
	old := asciiDotsCopy(t, path)
	assertDots(t, old, false)

	g, err := Open2(old, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := mustResolve(t, g, "/old/.."); got != ffsRootIno {
		t.Errorf("/old/.. = %d, want the root", got)
	}
	if err := g.MkDir("/new"); err != nil {
		t.Fatal(err)
	}
	if err := g.Rename("/old", "/new/old"); err != nil {
		t.Fatal(err)
	}
	if got := mustResolve(t, g, "/new/old/.."); got != mustResolve(t, g, "/new") {
		t.Errorf("/new/old/.. is %d after the move", got)
	}
	g.Close()
	raw, _ := os.ReadFile(old)
	var ascii, ebc int
	for _, o := range dotOffsets(t, old) {
		switch raw[o[0]+8] {
		case '.':
			ascii++
		case 0x4B:
			ebc++
		}
	}
	if ascii != 2 || ebc != 1 { // the root and /new/old keep theirs, /new is new
		t.Errorf("%d directories with ASCII dots and %d with EBCDIC, want 2 and 1", ascii, ebc)
	}
	fsckffs(t, old)
}
