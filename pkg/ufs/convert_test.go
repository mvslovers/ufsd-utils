package ufs

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mvslovers/ufsd-utils/v2/pkg/ebcdic"
)

const testPasswd = `# a passwd file
root:x:0:0:root:/:/bin/sh
nobody:x:65534:65534:nobody:/nonexistent:/bin/false
ibmuser:x:1001:100:IBM user:/u/ibmuser:/bin/sh
Ulf:x:1002:101::/u/ulf:/bin/sh
`

const testGroup = `root:x:0:
users:x:100:ibmuser
STAFF:x:200:ulf
`

// setOwner changes the owner, group and times of a format 1 inode.
func setInode(t *testing.T, img *Image, path string, f func(di *DiskInode)) uint32 {
	t.Helper()
	ino, err := img.ResolvePath(path)
	if err != nil {
		t.Fatal(err)
	}
	di, err := img.ReadInode(ino)
	if err != nil {
		t.Fatal(err)
	}
	f(di)
	if err := img.WriteInode(ino, di); err != nil {
		t.Fatal(err)
	}
	return ino
}

func owner(o, g string) func(di *DiskInode) {
	return func(di *DiskInode) {
		copy(di.Owner[:], encodeOwner(o))
		copy(di.Group[:], encodeOwner(g))
	}
}

// v1Time is a format 1 time in the old form: seconds and microseconds.
func v1Time(sec, usec uint32) TimeV {
	var tv TimeV
	putU32BE(tv.Raw[0:], sec)
	putU32BE(tv.Raw[4:], usec)
	return tv
}

// buildSource makes a format 1 image with everything convert has to carry.
func buildSource(t *testing.T, blk uint32) (*Image, map[string][]byte) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "src.img")
	img, err := Create(path, 24<<20, blk, 25.0, "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { img.Close() })
	content := map[string][]byte{}
	file := func(p string, n int, seed int64) {
		t.Helper()
		data := randBytes(n, seed)
		if err := img.CreateFile(p, data); err != nil {
			t.Fatalf("CreateFile %s: %v", p, err)
		}
		content[p] = data
	}

	img.MkDirAll("/etc")
	img.MkDirAll("/u/ibmuser/src")
	img.MkDirAll("/u/ulf")
	img.MkDir("/srv")
	file("/etc/passwd", 100, 1)
	file("/u/ibmuser/empty", 0, 2)
	file("/u/ibmuser/one", 1, 3)
	file("/u/ibmuser/src/a.c", 4095, 4)
	file("/u/ibmuser/src/b.c", 4096, 5)
	file("/u/ibmuser/src/c.c", 4097, 6)
	file("/u/ibmuser/mid", 100000, 7)
	file("/srv/single", int(blk)*(16+50), 8)                // single indirect
	file("/srv/double", int(blk)*(16+int(blk)/4+300)+17, 9) // double indirect
	if blk == 512 {
		file("/srv/triple", 512*(16+128+128*128+40)+3, 10) // triple indirect
	}
	img.CreateFile("/srv/59", nil)
	if err := img.CreateFile("/srv/"+strings.Repeat("N", 59), []byte("long name")); err != nil {
		t.Fatal(err)
	}
	content["/srv/"+strings.Repeat("N", 59)] = []byte("long name")
	// a directory that needs indirect blocks
	img.MkDir("/many")
	for i := 0; i < 600; i++ {
		file(fmt.Sprintf("/many/m%04d", i), i%97, int64(1000+i))
	}

	// symbolic links, a short, a long one, one that dangles
	img.Symlink(ebcdic.Encode("../etc/passwd", 0), "/u/ibmuser/link")
	img.Symlink(ebcdic.Encode(strings.Repeat("d/", 100)+"x", 0), "/u/ibmuser/longlink")
	img.Symlink(ebcdic.Encode("nowhere", 0), "/u/ulf/dangling")

	// a hole in a file: the blocks of a double indirect range that are not there
	{
		img.CreateFile("/srv/holey", nil)
		ino, _ := img.ResolvePath("/srv/holey")
		di, _ := img.ReadInode(ino)
		bsz := int(blk)
		for _, lbn := range []uint64{0, 3, 16 + uint64(blk/4) + 1, 16 + uint64(blk/4) + uint64(blk/4)*2 + 5} {
			b, err := img.AllocBlock()
			if err != nil {
				t.Fatal(err)
			}
			buf := bytes.Repeat([]byte{byte(lbn + 1)}, bsz)
			img.WriteSector(b, buf)
			if err := img.bmapSet(di, lbn, b); err != nil {
				t.Fatal(err)
			}
		}
		di.FileSize = uint32(bsz * (16 + int(blk/4) + int(blk/4)*2 + 6))
		di.Mode = IFREG | 0640
		img.WriteInode(ino, di)
		img.FlushSuperBlock()
		data, err := img.ReadFileData(ino)
		if err != nil {
			t.Fatal(err)
		}
		content["/srv/holey"] = data
	}

	// a second name for a file
	{
		ino, _ := img.ResolvePath("/u/ibmuser/src/b.c")
		if err := img.addDirEntry(ino2(t, img, "/u/ulf"), "b-again.c", ino); err != nil {
			t.Fatal(err)
		}
		di, _ := img.ReadInode(ino)
		di.NLink = 2
		img.WriteInode(ino, di)
	}

	// owners, permissions, times, code pages
	setInode(t, img, "/", owner("", "")) // unowned, as ufsd-utils creates them
	setInode(t, img, "/u/ibmuser", owner("IBMUSER", "USERS"))
	setInode(t, img, "/u/ibmuser/src/a.c", func(di *DiskInode) {
		owner("IBMUSER", "USERS")(di)
		di.Mode = IFREG | 0600
		di.CodePage = 1047
		di.MTime = v1Time(1700000000, 123456) // old form: seconds and microseconds
		di.ATime = v1Time(1600000000, 999999)
		di.CTime = TimeFromGo(time.Unix(1500000000, 789000000)) // new form: milliseconds
	})
	setInode(t, img, "/u/ibmuser/src/b.c", owner("ULF", "STAFF"))
	setInode(t, img, "/u/ulf", owner("ULF", "STAFF"))
	setInode(t, img, "/etc/passwd", func(di *DiskInode) {
		owner("ROOT", "ROOT")(di)
		di.MTime = TimeFromGo(time.Unix(4102444800, 0)) // 2100: beyond 2038
		di.ATime, di.CTime = TimeV{}, TimeV{}           // no time at all
	})
	img.FlushSuperBlock()
	return img, content
}

func ino2(t *testing.T, img *Image, p string) uint32 {
	ino, err := img.ResolvePath(p)
	if err != nil {
		t.Fatal(err)
	}
	return ino
}

func fileHash(t *testing.T, path string) [32]byte {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

func convertOpts(t *testing.T) ConvertOptions {
	pw, err := ParsePasswd(strings.NewReader(testPasswd))
	if err != nil {
		t.Fatal(err)
	}
	gr, err := ParseGroup(strings.NewReader(testGroup))
	if err != nil {
		t.Fatal(err)
	}
	return ConvertOptions{Passwd: pw, Group: gr}
}

// walkBoth lists a source tree and its conversion side by side and calls fn
// for every pair of inodes.
func walkBoth(t *testing.T, src *Image, dst *Image2, fn func(path string, s *Stat, d *Stat, sRaw []byte, sIno, dIno uint32)) {
	t.Helper()
	var walk func(sIno, dIno uint32, path string)
	walk = func(sIno, dIno uint32, path string) {
		se, err := src.List(sIno)
		if err != nil {
			t.Fatal(err)
		}
		de, err := dst.List(dIno)
		if err != nil {
			t.Fatal(err)
		}
		skip := func(es []Entry) (out []Entry) {
			for _, e := range es {
				if e.Name != "." && e.Name != ".." {
					out = append(out, e)
				}
			}
			return
		}
		se, de = skip(se), skip(de)
		if len(se) != len(de) {
			t.Fatalf("%s: %d entries in the source, %d in the copy", path, len(se), len(de))
		}
		for i := range se {
			if !bytes.Equal(se[i].Raw, de[i].Raw) {
				t.Errorf("%s: entry %d is % X in the source and % X in the copy", path, i, se[i].Raw, de[i].Raw)
			}
			ss, _ := src.Stat(se[i].Ino)
			ds, err := dst.Stat(de[i].Ino)
			if err != nil {
				t.Fatal(err)
			}
			p := path + "/" + se[i].Name
			fn(p, ss, ds, se[i].Raw, se[i].Ino, de[i].Ino)
			if ss.IsDir() {
				walk(se[i].Ino, de[i].Ino, p)
			}
		}
	}
	walk(InodeRoot, ffsRootIno, "")
}

func TestConvert(t *testing.T) {
	for _, blk := range []uint32{512, 4096} {
		blk := blk
		t.Run(fmt.Sprintf("blksize%d", blk), func(t *testing.T) {
			src, content := buildSource(t, blk)
			srcHash := fileHash(t, src.Path())
			dstPath := filepath.Join(t.TempDir(), "dst.img")
			opts := convertOpts(t)
			res, err := Convert(src, dstPath, opts)
			if err != nil {
				t.Fatalf("Convert: %v", err)
			}
			if fileHash(t, src.Path()) != srcHash {
				t.Error("convert changed the source image")
			}
			t.Logf("%+v", *res)
			if res.HardLinks != 1 || res.Symlinks != 3 || res.TimesClamped != 1 || len(res.Skipped) != 0 || len(res.ToNobody) != 0 {
				t.Errorf("result %+v", *res)
			}

			dst, err := Open2(dstPath, true)
			if err != nil {
				t.Fatal(err)
			}
			defer dst.Close()
			names := 0
			walkBoth(t, src, dst, func(p string, s, d *Stat, raw []byte, sIno, dIno uint32) {
				names++
				if s.Mode != d.Mode {
					t.Errorf("%s: mode %04o became %04o", p, s.Mode, d.Mode)
				}
				if s.Size != d.Size && !s.IsDir() {
					t.Errorf("%s: size %d became %d", p, s.Size, d.Size)
				}
				if d.CodePage != s.CodePage {
					t.Errorf("%s: code page %d became %d", p, s.CodePage, d.CodePage)
				}
				switch {
				case s.IsRegular():
					a, _ := src.ReadFileData(sIno)
					b, err := dst.ReadFileData(dIno)
					if err != nil || !bytes.Equal(a, b) {
						t.Errorf("%s: content differs (%v)", p, err)
					}
					if want, ok := content[p]; ok && !bytes.Equal(want, b) {
						t.Errorf("%s: content differs from what was written", p)
					}
				case s.IsSymlink():
					a, _ := src.ReadLink(sIno)
					b, err := dst.ReadLink(dIno)
					if err != nil || !bytes.Equal(a, b) {
						t.Errorf("%s: link target % X became % X (%v)", p, a, b, err)
					}
				}
			})
			if names < 600 {
				t.Errorf("only %d names compared", names)
			}

			// owners, through the passwd and group files
			uidgid := func(p string) (uint32, uint32) {
				ino, err := dst.ResolvePath(p)
				if err != nil {
					t.Fatal(err)
				}
				st, _ := dst.Stat(ino)
				return st.UID, st.GID
			}
			for p, want := range map[string][2]uint32{
				"/":                  {0, 0},      // unowned: root
				"/u/ibmuser":         {1001, 100}, // USERS from the group file
				"/u/ibmuser/src/a.c": {1001, 100},
				"/u/ibmuser/src/b.c": {1002, 200}, // ULF is "Ulf" in passwd, STAFF in the group file
				"/u/ulf":             {1002, 200},
				"/etc/passwd":        {0, 0},      // ROOT is "root"; the group falls back to the user's gid
				"/u/ulf/b-again.c":   {1002, 200}, // the second name of b.c
				"/srv/double":        {0, 0},      // no owner
			} {
				if u, g := uidgid(p); u != want[0] || g != want[1] {
					t.Errorf("%s: owner %d/%d, want %d/%d", p, u, g, want[0], want[1])
				}
			}

			// times: the old form is seconds and microseconds, the new one milliseconds
			a, _ := dst.ResolvePath("/u/ibmuser/src/a.c")
			st, _ := dst.Stat(a)
			if st.MTime.Unix() != 1700000000 || st.MTime.Nanosecond() != 123456000 {
				t.Errorf("mtime %v, want 1700000000.123456", st.MTime)
			}
			if st.ATime.Unix() != 1600000000 || st.ATime.Nanosecond() != 999999000 {
				t.Errorf("atime %v, want 1600000000.999999", st.ATime)
			}
			if st.CTime.Unix() != 1500000000 || st.CTime.Nanosecond() != 789000000 {
				t.Errorf("ctime %v, want 1500000000.789", st.CTime)
			}
			p, _ := dst.ResolvePath("/etc/passwd")
			st, _ = dst.Stat(p)
			if st.MTime.Unix() != 1<<31-1 {
				t.Errorf("a time in 2100 became %v, want the last second of 2038", st.MTime)
			}
			if st.ATime.Unix() != 0 || st.CTime.Unix() != 0 {
				t.Errorf("no time became %v and %v", st.ATime, st.CTime)
			}

			// the two names of one file are one inode in the copy
			x, _ := dst.ResolvePath("/u/ibmuser/src/b.c")
			y, _ := dst.ResolvePath("/u/ulf/b-again.c")
			if x != y {
				t.Errorf("the hard link became two files: %d and %d", x, y)
			} else if st, _ := dst.Stat(x); st.NLink != 2 {
				t.Errorf("link count %d, want 2", st.NLink)
			}
			dst.Close()

			assertDots(t, dstPath, true)
			fsck2(t, dstPath)
			if haveTool("fsck_ffs") {
				fsckffs(t, dstPath)
			}
			// the copy is a format 2 image like any other: it can be written to
			fs, err := OpenFS(dstPath, false)
			if err != nil {
				t.Fatal(err)
			}
			if err := fs.CreateFile("/u/new", []byte("after the conversion")); err != nil {
				t.Fatal(err)
			}
			if err := fs.RemoveAll("/many"); err != nil {
				t.Fatal(err)
			}
			checkFS(t, fs)
			fs.Close()
		})
	}
}

func TestConvertRefusals(t *testing.T) {
	src, _ := buildSource(t, 4096)
	dir := t.TempDir()
	dst := filepath.Join(dir, "dst.img")

	// owners that no file knows
	_, err := Convert(src, dst, ConvertOptions{})
	if err == nil || !strings.Contains(err.Error(), "owner IBMUSER") || !strings.Contains(err.Error(), "group STAFF") {
		t.Errorf("without a passwd file: %v", err)
	}
	if _, statErr := os.Stat(dst); statErr == nil {
		t.Error("a refused conversion left an image")
	}
	pw, _ := ParsePasswd(strings.NewReader(testPasswd))
	_, err = Convert(src, dst, ConvertOptions{Passwd: pw}) // no group file: USERS and STAFF are unknown
	if err == nil || !strings.Contains(err.Error(), "group USERS") || strings.Contains(err.Error(), "IBMUSER") {
		t.Errorf("without a group file: %v", err)
	}

	// or map them to nobody
	res, err := Convert(src, dst, ConvertOptions{Passwd: pw, Nobody: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(res.ToNobody, ","); got != "group STAFF,group USERS" {
		t.Errorf("mapped to nobody: %s", got)
	}
	d, _ := Open2(dst, true)
	ino, _ := d.ResolvePath("/u/ibmuser")
	st, _ := d.Stat(ino)
	if st.UID != 1001 || st.GID != nobody {
		t.Errorf("/u/ibmuser is %d/%d, want 1001/65534", st.UID, st.GID)
	}
	d.Close()

	// an existing destination is never overwritten
	if _, err := Convert(src, dst, convertOpts(t)); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("existing destination: %v", err)
	}
	if _, err := os.Stat(dst); err != nil {
		t.Error("the existing destination is gone")
	}

	// too small, and then nothing is left
	small := filepath.Join(dir, "small.img")
	_, err = Convert(src, small, ConvertOptions{Passwd: pw, Nobody: true, Size: 3 << 20})
	if err == nil {
		t.Error("a conversion into 3 MB succeeded")
	}
	if _, statErr := os.Stat(small); statErr == nil {
		t.Error("a failed conversion left an image")
	}
}

// The inode density follows the number of inodes of the source.
func TestConvertManyInodes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "src.img")
	src, err := Create(path, 24<<20, 4096, 50.0, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	const n = 3000
	for i := 0; i < n; i++ {
		if err := src.CreateFile(fmt.Sprintf("/f%d", i), []byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
	}
	dst := filepath.Join(t.TempDir(), "dst.img")
	res, err := Convert(src, dst, ConvertOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Files != n {
		t.Errorf("%d files converted, want %d", res.Files, n)
	}
	if got := res.Geometry.FreeInodes; got < 100 {
		t.Errorf("%d inodes left free", got)
	}
	fsck2(t, dst)
	if res.Geometry.InodesPerGroup*res.Geometry.Groups <= 24<<20/8192 {
		t.Errorf("the density was not lowered: %d inodes in 24 MB", res.Geometry.InodesPerGroup*res.Geometry.Groups)
	}
}

func TestParseIDFiles(t *testing.T) {
	pw, err := ParsePasswd(strings.NewReader(testPasswd))
	if err != nil {
		t.Fatal(err)
	}
	if e := pw["ULF"]; e.UID != 1002 || e.GID != 101 {
		t.Errorf("Ulf: %+v", e)
	}
	if len(pw) != 4 {
		t.Errorf("%d entries", len(pw))
	}
	pw2, _ := ParsePasswd(strings.NewReader("a:x:1:1\na:x:2:2\n"))
	if pw2["A"].UID != 1 {
		t.Errorf("the first of two lines must count: %+v", pw2["A"])
	}
	for _, bad := range []string{"noid\n", "a:x:one:1\n", "a:x:1:-1\n", ":x:1:1\n", "a:x:99999999999:1\n"} {
		if _, err := ParsePasswd(strings.NewReader(bad)); err == nil {
			t.Errorf("passwd line %q accepted", bad)
		}
	}
	gr, err := ParseGroup(strings.NewReader(testGroup))
	if err != nil || gr["STAFF"] != 200 || gr["USERS"] != 100 {
		t.Errorf("group: %v %v", gr, err)
	}
	if _, err := ParseGroup(strings.NewReader("g:x\n")); err == nil {
		t.Error("a group line without a gid was accepted")
	}
}

// The message for an image that is too small names what the whole source
// holds, not what was copied before the failure; here the first file is the
// one that does not fit.
func TestConvertTooSmallNamesTheSource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "src.img")
	src, err := Create(path, 8<<20, 4096, 10.0, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	const big = 3 << 20
	if err := src.CreateFile("/big", randBytes(big, 1)); err != nil {
		t.Fatal(err)
	}
	if err := src.CreateFile("/small", []byte("x")); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "dst.img")
	_, err = Convert(src, dst, ConvertOptions{Size: 1 << 20})
	want := fmt.Sprintf("%d bytes of file data", big+1)
	if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "3 inodes") {
		t.Errorf("error = %v, want it to say %q and 3 inodes", err, want)
	}
	if _, statErr := os.Stat(dst); statErr == nil {
		t.Error("a failed conversion left an image")
	}
}

// Options that Create2 refuses are refused by Convert with the same message,
// before the inode density is searched, and leave no image.
func TestConvertRefusesBadGeometry(t *testing.T) {
	src, _ := buildSource(t, 4096)
	for _, tc := range []struct {
		name string
		co   CreateOptions
		want string
	}{
		{"fragsize not a power of two", CreateOptions{FragSize: 99}, "invalid fragment size 99"},
		{"fragsize larger than the block", CreateOptions{FragSize: 8192}, "invalid fragment size 8192"},
		{"block size", CreateOptions{BlockSize: 1000}, "invalid block size 1000"},
		{"group size", CreateOptions{GroupSize: 4096}, "group size 4096 is too small"},
	} {
		dst := filepath.Join(t.TempDir(), "dst.img")
		_, err := Convert(src, dst, ConvertOptions{Nobody: true, Create: tc.co})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want %q", tc.name, err, tc.want)
		}
		if _, statErr := os.Stat(dst); statErr == nil {
			t.Errorf("%s: a refused conversion left an image", tc.name)
		}
	}
}

// A second name of an object that is skipped is skipped too; it must not
// become a link to inode 0.
func TestConvertSkipsEveryNameOfASkippedObject(t *testing.T) {
	path := filepath.Join(t.TempDir(), "src.img")
	src, err := Create(path, 4<<20, 4096, 10.0, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if err := src.CreateFile("/dev1", nil); err != nil {
		t.Fatal(err)
	}
	if err := src.CreateFile("/keep", []byte("data")); err != nil {
		t.Fatal(err)
	}
	ino := setInode(t, src, "/dev1", func(di *DiskInode) { di.Mode = IFCHR | 0600; di.NLink = 2 })
	if err := src.addDirEntry(InodeRoot, "dev2", ino); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "dst.img")
	res, err := Convert(src, dst, ConvertOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Skipped) != 2 || res.HardLinks != 0 || res.Files != 1 {
		t.Errorf("skipped %v, %d hard links, %d files; want both names skipped, no link, one file", res.Skipped, res.HardLinks, res.Files)
	}
	fsck2(t, dst)
	d, err := Open2(dst, true)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, p := range []string{"/dev1", "/dev2"} {
		if _, err := d.ResolvePath(p); err == nil {
			t.Errorf("%s exists in the new image", p)
		}
	}
}
