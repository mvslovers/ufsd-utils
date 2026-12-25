package ufs

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mvslovers/ufsd-utils/v2/pkg/ebcdic"
)

// UFSD's UFSFMT writes a UFS1 superblock without FS_FLAGS_UPDATED: the size,
// the data size, the summary address, the time and the totals are only in the
// 32-bit fields, and fs_sblockloc and the 64-bit fields are zero.

// ufsfmtImage unpacks the disk that UFSFMT wrote (testdata/README.md).
func ufsfmtImage(t *testing.T) string {
	t.Helper()
	src, err := os.Open(filepath.Join("testdata", "ufsfmt.img.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	z, err := gzip.NewReader(src)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ufsfmt.img")
	if err := os.WriteFile(path, raw, 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

// patchSuperblock changes the primary superblock of an image file.
func patchSuperblock(t *testing.T, path string, patch func(sb []byte)) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	sb := make([]byte, ffsSBLen)
	if _, err := file.ReadAt(sb, ffsSBOff); err != nil {
		t.Fatal(err)
	}
	patch(sb)
	if _, err := file.WriteAt(sb, ffsSBOff); err != nil {
		t.Fatal(err)
	}
}

// assertOldForm checks that the superblock is still the older form.
func assertOldForm(t *testing.T, path string) {
	t.Helper()
	patchSuperblock(t, path, func(sb []byte) {
		if sb[sbOldFlags]&ffsFlagsUpdated != 0 {
			t.Error("FS_FLAGS_UPDATED is set")
		}
		for _, off := range []int{sbSblockloc, sbCstotal, sbCstotal + 8, sbCstotal + 16, sbCstotal + 24,
			sbTime, sbSize, sbDsize, sbCsaddr} {
			if v := be.Uint64(sb[off:]); v != 0 {
				t.Errorf("64-bit field at offset %d is %d, want 0", off, v)
			}
		}
	})
}

func openRO(t *testing.T, path string) *Image2 {
	t.Helper()
	f, err := Open2(path, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// writeAndReadBack writes directories and files of all sizes, removes some
// and compares the rest after a fresh open.
func writeAndReadBack(t *testing.T, path string) {
	t.Helper()
	f, err := Open2(path, false)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"/top":       []byte("abc"),
		"/d/empty":   nil,
		"/d/frag":    randBytes(3000, 1),
		"/d/block":   randBytes(4096, 2),
		"/d/e/big":   randBytes(2500000, 3), // more than one group
		"/d/e/small": randBytes(70000, 4),
	}
	if err := f.MkDirAll("/d/e"); err != nil {
		t.Fatal(err)
	}
	for p, data := range files {
		if err := f.CreateFile(p, data); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
	if err := f.CreateFile("/d/gone", randBytes(300000, 5)); err != nil {
		t.Fatal(err)
	}
	if err := f.Remove("/d/gone"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	r := openRO(t, path)
	for p, data := range files {
		if got := readFile(t, r, p); !bytes.Equal(got, data) {
			t.Errorf("%s: %d bytes read back, %d written", p, len(got), len(data))
		}
	}
}

func TestUFSFMTDisk(t *testing.T) {
	path := ufsfmtImage(t)
	if f, err := Detect(path); err != nil || f != Format2 {
		t.Fatalf("Detect = %v, %v", f, err)
	}
	fsck2(t, path)

	r := openRO(t, path)
	g := r.Geometry()
	if g.BlockSize != 4096 || g.FragSize != 1024 || g.Groups != 3 || g.Fragments != 5120 || g.FragsPerGroup != 2048 {
		t.Errorf("geometry %+v", g)
	}
	if g.Created.Unix() != 1700000000 {
		t.Errorf("written %d, want 1700000000", g.Created.Unix())
	}
	if g.DataFrags == 0 || g.DataFrags >= g.Fragments {
		t.Errorf("%d data fragments of %d", g.DataFrags, g.Fragments)
	}
	// root, /etc, passwd and group, and the two inodes that are never used
	if g.Dirs != 2 || g.FreeInodes != uint64(g.Groups*g.InodesPerGroup)-6 {
		t.Errorf("%d dirs, %d free inodes of %d", g.Dirs, g.FreeInodes, g.Groups*g.InodesPerGroup)
	}
	if got := names(t, r, "/"); !reflect.DeepEqual(got, []string{"etc"}) {
		t.Errorf("root holds %v", got)
	}
	if got := names(t, r, "/etc"); !reflect.DeepEqual(got, []string{"group", "passwd"}) {
		t.Errorf("/etc holds %v", got)
	}
	passwd := string(ebcdic.Decode(readFile(t, r, "/etc/passwd")))
	if !strings.HasPrefix(passwd, "root:x:0:0:root:/:\n") {
		t.Errorf("/etc/passwd is %q", passwd)
	}

	writeAndReadBack(t, path)
	assertOldForm(t, path)
	fsck2(t, path)
	if haveTool("fsck_ffs") {
		fsckffs(t, path)
	}
	after := openRO(t, path).Geometry()
	if after.Created.Unix() <= 1700000000 {
		t.Errorf("the time of the last write was not stored: %d", after.Created.Unix())
	}
	if after.DataFrags != g.DataFrags || after.Fragments != g.Fragments {
		t.Errorf("size changed: %+v, before %+v", after, g)
	}
}

// The same form, made from an image of this tool.
func TestOldSuperblock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.img")
	f, err := Create2(path, 40<<20, CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.CreateFile("/before", []byte("kept")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	want := openRO(t, path).Geometry()

	patchSuperblock(t, path, func(sb []byte) {
		sb[sbOldFlags] &^= ffsFlagsUpdated
		clear(sb[sbSblockloc : sbSblockloc+8])
		clear(sb[sbCstotal : sbCstotal+32])
		clear(sb[sbTime : sbTime+8])
		clear(sb[sbSize : sbSize+8])
		clear(sb[sbDsize : sbDsize+8])
		clear(sb[sbCsaddr : sbCsaddr+8])
	})

	r := openRO(t, path)
	if got := r.Geometry(); got != want {
		t.Errorf("geometry %+v, want %+v", got, want)
	}
	if got := names(t, r, "/"); !reflect.DeepEqual(got, []string{"before"}) {
		t.Errorf("root holds %v", got)
	}
	writeAndReadBack(t, path)
	if got := readFile(t, openRO(t, path), "/before"); string(got) != "kept" {
		t.Errorf("/before is %q", got)
	}
	assertOldForm(t, path)
	fsck2(t, path)
}

func TestSuperblockLocation(t *testing.T) {
	for _, loc := range []uint64{1, 4096, 65536, 1 << 32} {
		path := filepath.Join(t.TempDir(), "x.img")
		f, err := Create2(path, 4<<20, CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		patchSuperblock(t, path, func(sb []byte) { be.PutUint64(sb[sbSblockloc:], loc) })
		g, err := Open2(path, true)
		if err == nil {
			g.Close()
			t.Errorf("location %d: accepted", loc)
		} else if !strings.Contains(err.Error(), "superblock location") {
			t.Errorf("location %d: %v", loc, err)
		}
	}
}
