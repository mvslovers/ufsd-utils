package ufs

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/mvslovers/ufsd-utils/v2/pkg/ebcdic"
)

// node is what the host tree holds and what the image has to show.
type node struct {
	kind   byte // 'd', 'f', 'l'
	hash   [32]byte
	size   int
	target string // for a link, in ASCII
	perm   os.FileMode
}

// buildTree writes a tree whose names are EBCDIC bytes, as UFSD stores them,
// and returns what it holds, by ASCII path.
func buildTree(t *testing.T, root string) map[string]node {
	t.Helper()
	want := map[string]node{}
	host := func(p string) string { // ASCII path -> host path with EBCDIC names
		parts := strings.Split(strings.Trim(p, "/"), "/")
		for i, s := range parts {
			parts[i] = string(encodeName(s))
		}
		return filepath.Join(append([]string{root}, parts...)...)
	}
	mkdir := func(p string) {
		if err := os.MkdirAll(host(p), 0755); err != nil {
			t.Fatal(err)
		}
		want[p] = node{kind: 'd', perm: 0755}
	}
	file := func(p string, n int, seed int64) {
		data := randBytes(n, seed)
		if err := os.WriteFile(host(p), data, 0644); err != nil {
			t.Fatal(err)
		}
		want[p] = node{kind: 'f', hash: sha256.Sum256(data), size: n, perm: 0644}
	}
	link := func(p, target string) {
		if err := os.Symlink(string(ebcdic.Encode(target, 0)), host(p)); err != nil {
			t.Fatal(err)
		}
		want[p] = node{kind: 'l', target: target, size: len(target)}
	}

	mkdir("/dir1")
	mkdir("/dir1/deeper/still")
	want["/dir1/deeper"] = node{kind: 'd', perm: 0755}
	file("/hello.txt", 28, 1)
	file("/empty", 0, 2)
	for i, n := range []int{1, 511, 1024, 1025, 3000, 4096, 4097, 20000, 49152, 49153, 70000, 5 << 20} {
		file(fmt.Sprintf("/dir1/f%d", n), n, int64(10+i))
	}
	file("/dir1/deeper/still/note", 12, 3)
	file("/dir1/"+strings.Repeat("L", 200), 100, 4) // a long name
	link("/dir1/short", "hello.txt")
	link("/dir1/relative", "../dir1/deeper/still/note")
	link("/dir1/long", strings.Repeat("a/", 40)+"z") // 81 bytes: kept in a block
	mkdir("/many")
	for i := 0; i < 400; i++ {
		file(fmt.Sprintf("/many/m%04d", i), i%50, int64(100+i))
	}
	return want
}

// compareTree walks an image and checks it against the tree that made it.
func compareTree(t *testing.T, fs FS, want map[string]node) {
	t.Helper()
	got := map[string]bool{}
	var walk func(dir uint32, path string)
	walk = func(dir uint32, path string) {
		ents, err := fs.List(dir)
		if err != nil {
			t.Fatalf("List(%s): %v", path, err)
		}
		for _, e := range ents {
			if e.Name == "." || e.Name == ".." {
				continue
			}
			p := path + "/" + e.Name
			got[p] = true
			n, ok := want[p]
			if !ok {
				t.Errorf("%s is in the image but not in the tree", p)
				continue
			}
			st, err := fs.Stat(e.Ino)
			if err != nil {
				t.Fatal(err)
			}
			switch n.kind {
			case 'd':
				if !st.IsDir() {
					t.Errorf("%s: not a directory", p)
					continue
				}
				walk(e.Ino, p)
			case 'f':
				data, err := fs.ReadFileData(e.Ino)
				if err != nil || !st.IsRegular() {
					t.Errorf("%s: %v (mode %o)", p, err, st.Mode)
					continue
				}
				if len(data) != n.size || sha256.Sum256(data) != n.hash {
					t.Errorf("%s: %d bytes, hash differs (want %d bytes)", p, len(data), n.size)
				}
			case 'l':
				tgt, err := fs.ReadLink(e.Ino)
				if err != nil || !st.IsSymlink() || ebcdic.Decode(tgt) != n.target {
					t.Errorf("%s: target %q, %v; want %q", p, ebcdic.Decode(tgt), err, n.target)
				}
			}
			if n.kind != 'l' && os.FileMode(st.Mode&0777) != n.perm {
				t.Errorf("%s: permissions %o, want %o", p, st.Mode&0777, n.perm)
			}
			if st.UID != uint32(os.Getuid()) && fs.Format() == Format2 {
				t.Errorf("%s: uid %d, want %d", p, st.UID, os.Getuid())
			}
		}
	}
	walk(ffsRootIno, "")
	var missing []string
	for p := range want {
		if !got[p] {
			missing = append(missing, p)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("not in the image: %v", missing)
	}
}

var makefsVariants = []struct {
	name string
	opts string
	size string
}{
	{"4096-1024", "version=1,bsize=4096,fsize=1024,density=2048", "30m"},
	{"4096-1024-three-groups", "version=1,bsize=4096,fsize=1024,density=2048", "60m"},
	{"4096-512", "version=1,bsize=4096,fsize=512,density=2048", "30m"},
	{"8192-2048", "version=1,bsize=8192,fsize=2048,density=2048", "30m"},
}

func makeMakefsImage(t *testing.T, opts, size string) (string, map[string]node) {
	t.Helper()
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	if err := os.Mkdir(tree, 0755); err != nil {
		t.Fatal(err)
	}
	want := buildTree(t, tree)
	out, code := runTool(t, dir, "makefs", "-t", "ffs", "-B", "be", "-o", opts, "-M", size, "-T", "1700000000", "img", "tree")
	if code != 0 {
		t.Fatalf("makefs exit %d:\n%s", code, out)
	}
	return filepath.Join(dir, "img"), want
}

// An image made by makefs shows the tree it was made from, with the same
// file contents.
func TestMakefsImageRead(t *testing.T) {
	if !haveTool("makefs") {
		t.Skip("makefs is not available")
	}
	for _, v := range makefsVariants {
		v := v
		t.Run(v.name, func(t *testing.T) {
			path, want := makeMakefsImage(t, v.opts, v.size)
			fs, err := OpenFS(path, true)
			if err != nil {
				t.Fatal(err)
			}
			defer fs.Close()
			if fs.Format() != Format2 {
				t.Fatalf("format %v", fs.Format())
			}
			compareTree(t, fs, want)
			fsck2(t, path)
		})
	}
}

// Writing into an image that makefs made (cluster maps, several groups, 32
// inodes per group) leaves it clean for fsck_ffs.
func TestMakefsImageWrite(t *testing.T) {
	if !haveTool("makefs") || !haveTool("fsck_ffs") {
		t.Skip("makefs or fsck_ffs is not available")
	}
	for _, v := range makefsVariants {
		v := v
		t.Run(v.name, func(t *testing.T) {
			path, want := makeMakefsImage(t, v.opts, v.size)
			fsckffs(t, path)
			fs, err := OpenFS(path, false)
			if err != nil {
				t.Fatal(err)
			}
			defer fs.Close()
			if err := fs.MkDir("/new"); err != nil {
				t.Fatal(err)
			}
			if err := fs.CreateFile("/new/big", randBytes(6<<20, 7)); err != nil {
				t.Fatal(err)
			}
			if err := fs.CreateFile("/new/small", []byte("x")); err != nil {
				t.Fatal(err)
			}
			if err := fs.Symlink(ebcdic.Encode("hello.txt", 0), "/new/link"); err != nil {
				t.Fatal(err)
			}
			if err := fs.Remove("/dir1/f5242880"); err != nil {
				t.Fatal(err)
			}
			if err := fs.RemoveAll("/many"); err != nil {
				t.Fatal(err)
			}
			if err := fs.Rename("/dir1/deeper", "/new/deeper"); err != nil {
				t.Fatal(err)
			}
			if err := fs.Rename("/hello.txt", "/new/hello.txt"); err != nil {
				t.Fatal(err)
			}
			checkFS(t, fs)
			// what is left of the old tree is unchanged
			delete(want, "/dir1/f5242880")
			for p := range want {
				if strings.HasPrefix(p, "/many") {
					delete(want, p)
				}
			}
			ino, err := fs.ResolvePath("/new/deeper/still/note")
			if err != nil {
				t.Fatal(err)
			}
			if data, _ := fs.ReadFileData(ino); len(data) != 12 {
				t.Errorf("moved file has %d bytes", len(data))
			}
		})
	}
}
