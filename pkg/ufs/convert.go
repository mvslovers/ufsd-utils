package ufs

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Convert copies a format 1 image into a new format 2 image: the same tree
// with the same names (the bytes of every name unchanged), the same file
// contents, symbolic links, hard links and permissions. Format 1 names its
// owners; format 2 numbers them, so the owner and group names are mapped
// through a passwd file (and, for groups, a group file). The times are
// converted from format 1's two forms to seconds and nanoseconds.

// nobody is the uid and gid of a name that no file knows; it is also what
// UFSD 2.0 runs a caller it does not know as.
const nobody = 65534

// PasswdEntry is a line of a passwd file that Convert needs.
type PasswdEntry struct {
	UID, GID uint32
}

// ParsePasswd reads a passwd file (name:x:uid:gid:comment:home:shell). The
// names are matched without regard to case, as UFSD matches an MVS user id.
// If a name occurs twice, the first line counts.
func ParsePasswd(r io.Reader) (map[string]PasswdEntry, error) {
	out := map[string]PasswdEntry{}
	err := eachLine(r, 4, func(n int, f []string) error {
		uid, err := parseID(f[2])
		if err != nil {
			return fmt.Errorf("line %d: uid %q", n, f[2])
		}
		gid, err := parseID(f[3])
		if err != nil {
			return fmt.Errorf("line %d: gid %q", n, f[3])
		}
		if _, dup := out[strings.ToUpper(f[0])]; !dup {
			out[strings.ToUpper(f[0])] = PasswdEntry{uid, gid}
		}
		return nil
	})
	return out, err
}

// ParseGroup reads a group file (name:x:gid:member,member,...).
func ParseGroup(r io.Reader) (map[string]uint32, error) {
	out := map[string]uint32{}
	err := eachLine(r, 3, func(n int, f []string) error {
		gid, err := parseID(f[2])
		if err != nil {
			return fmt.Errorf("line %d: gid %q", n, f[2])
		}
		if _, dup := out[strings.ToUpper(f[0])]; !dup {
			out[strings.ToUpper(f[0])] = gid
		}
		return nil
	})
	return out, err
}

func parseID(s string) (uint32, error) {
	n, err := strconv.ParseUint(s, 10, 32)
	return uint32(n), err
}

// eachLine calls fn with the colon-separated fields of every line that is
// neither blank nor a comment.
func eachLine(r io.Reader, minFields int, fn func(n int, f []string) error) error {
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, ":")
		if len(f) < minFields || f[0] == "" {
			return fmt.Errorf("line %d: %q is not a valid entry", n, line)
		}
		if err := fn(n, f); err != nil {
			return err
		}
	}
	return sc.Err()
}

// ConvertOptions say how to convert.
type ConvertOptions struct {
	// Passwd maps owner names to uids. It may be nil if no inode has an
	// owner. Group maps group names to gids; a group name it does not know
	// is looked up as a user name in Passwd and takes that user's gid.
	Passwd map[string]PasswdEntry
	Group  map[string]uint32
	// Nobody maps a name that is in no file to uid and gid 65534 instead of
	// refusing the conversion.
	Nobody bool
	// Size is the size of the new image; 0 takes the size of the source.
	Size int64
	// Create sets the block size, fragment size, inode density and group
	// size of the new image; Format, UID and GID are ignored.
	Create CreateOptions
}

// ConvertResult says what was converted.
type ConvertResult struct {
	Dirs, Files, Symlinks, HardLinks int
	Bytes                            uint64   // file data
	Skipped                          []string // objects format 2 cannot be given
	ToNobody                         []string // names mapped to 65534
	TimesClamped                     int      // times after January 2038
	Size                             int64
	Geometry                         Geometry
}

// cnode is an object of the source tree.
type cnode struct {
	name []byte // as stored
	path string
	ino  uint32
	di   *DiskInode
	kids []*cnode
	dup  bool // another name of an inode seen before
}

func (c *cnode) isDir() bool { return c.di.Mode&IFMT == IFDIR }

type converter struct {
	src    *Image
	dst    *Image2
	opts   ConvertOptions
	res    *ConvertResult
	dstIno map[uint32]uint32 // source inode -> new inode
	dirs   []dirAttr         // directories, whose times are set last
	nobody map[string]bool
	total  uint64 // bytes of file data in the source, from the scan
}

type dirAttr struct {
	ino uint32
	a   attrs
}

// Convert converts src into a new image at dstPath, which must not exist.
// On an error the new image is removed.
func Convert(src *Image, dstPath string, o ConvertOptions) (*ConvertResult, error) {
	if _, err := os.Lstat(dstPath); err == nil {
		return nil, fmt.Errorf("%s already exists", dstPath)
	}
	if _, _, _, _, err := checkCreate2Options(o.Create); err != nil {
		return nil, err
	}
	c := &converter{src: src, opts: o, res: &ConvertResult{}, dstIno: map[uint32]uint32{}, nobody: map[string]bool{}}

	root, nInodes, err := c.scan()
	if err != nil {
		return nil, err
	}
	if err := c.checkNames(root); err != nil {
		return nil, err
	}

	size := o.Size
	if size == 0 {
		st, err := os.Stat(src.Path())
		if err != nil {
			return nil, err
		}
		size = st.Size()
	}
	co := o.Create
	co.Format = Format2
	co.UID, co.GID = 0, 0
	if co.BytesPerInode == 0 {
		co.BytesPerInode, err = c.density(size, nInodes)
		if err != nil {
			return nil, err
		}
	}
	dst, err := Create2(dstPath, size, co)
	if err != nil {
		return nil, err
	}
	c.dst = dst
	fail := func(err error) (*ConvertResult, error) {
		dst.Close()
		os.Remove(dstPath)
		return nil, err
	}
	dst.SetBatch(true)

	rootAttrs, err := c.attrsOf(root)
	if err != nil {
		return fail(err)
	}
	c.dstIno[root.ino] = ffsRootIno
	c.dirs = append(c.dirs, dirAttr{ffsRootIno, rootAttrs})
	if err := c.build(root, ffsRootIno); err != nil {
		if errors.Is(err, errNoSpace) || errors.Is(err, errNoInodes) {
			err = fmt.Errorf("%w: the source holds %d inodes and %d bytes of file data; use a larger --size",
				err, nInodes, c.total)
		}
		return fail(err)
	}
	for _, d := range c.dirs {
		if err := dst.setAttrs(d.ino, d.a); err != nil {
			return fail(err)
		}
	}
	if err := dst.Flush(); err != nil {
		return fail(err)
	}
	c.res.Size = size
	c.res.Geometry = dst.Geometry()
	for n := range c.nobody {
		c.res.ToNobody = append(c.res.ToNobody, n)
	}
	sort.Strings(c.res.ToNobody)
	if err := dst.Close(); err != nil {
		os.Remove(dstPath)
		return nil, err
	}
	return c.res, nil
}

// scan reads the whole source tree.
func (c *converter) scan() (*cnode, int, error) {
	rdi, err := c.src.ReadInode(InodeRoot)
	if err != nil {
		return nil, 0, err
	}
	if rdi.Mode&IFMT != IFDIR {
		return nil, 0, fmt.Errorf("the root inode is not a directory")
	}
	root := &cnode{path: "/", ino: InodeRoot, di: rdi}
	seen := map[uint32]bool{InodeRoot: true}
	var walk func(dir *cnode, depth int) error
	walk = func(dir *cnode, depth int) error {
		if depth > 512 {
			return fmt.Errorf("%s: directories nested deeper than 512", dir.path)
		}
		des, err := c.src.ReadDir(dir.ino)
		if err != nil {
			return fmt.Errorf("%s: %w", dir.path, err)
		}
		for _, de := range des {
			raw := de.Name[:]
			for i, b := range raw {
				if b == 0 {
					raw = raw[:i]
					break
				}
			}
			if n := decodeName(raw); n == "." || n == ".." {
				continue
			}
			path := strings.TrimSuffix(dir.path, "/") + "/" + decodeName(raw)
			if len(raw) == 0 {
				return fmt.Errorf("%s: an entry without a name (inode %d)", dir.path, de.InodeNumber)
			}
			di, err := c.src.ReadInode(de.InodeNumber)
			if err != nil || de.InodeNumber < 2 {
				return fmt.Errorf("%s: inode %d cannot be read", path, de.InodeNumber)
			}
			if di.Mode == 0 || di.Mode == 0xFFFF {
				return fmt.Errorf("%s: names inode %d, which is free", path, de.InodeNumber)
			}
			n := &cnode{name: append([]byte(nil), raw...), path: path, ino: de.InodeNumber, di: di}
			if seen[n.ino] {
				if di.Mode&IFMT == IFDIR {
					return fmt.Errorf("%s: directory inode %d has a second name", path, n.ino)
				}
				n.dup = true
			}
			if !n.dup && di.Mode&IFMT == IFREG {
				c.total += uint64(di.FileSize)
			}
			seen[n.ino] = true
			dir.kids = append(dir.kids, n)
			if di.Mode&IFMT == IFDIR && !n.dup {
				if err := walk(n, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(root, 0); err != nil {
		return nil, 0, err
	}
	return root, len(seen), nil
}

// density picks the bytes per inode that leaves room for the inodes of the
// source: 8192 if that is enough.
func (c *converter) density(size int64, nInodes int) (uint32, error) {
	bs, fs := uint32(DefaultBlockSize), uint32(defaultFragSize)
	if c.opts.Create.BlockSize != 0 {
		bs = c.opts.Create.BlockSize
	}
	if c.opts.Create.FragSize != 0 {
		fs = c.opts.Create.FragSize
	}
	group := uint32(defaultGroupSize)
	if c.opts.Create.GroupSize != 0 {
		group = c.opts.Create.GroupSize
	}
	want := uint64(nInodes) + uint64(nInodes)/8 + 16
	for d := uint32(defaultBytesPerInode); d >= fs; d /= 2 {
		g, err := planGeometry(size, bs, fs, d, group)
		if err != nil {
			return 0, err
		}
		if g.ncg*g.ipg >= want {
			return d, nil
		}
	}
	return 0, fmt.Errorf("an image of %d bytes cannot hold the %d inodes of the source; use a larger --size", size, nInodes)
}

// checkNames maps every owner and group name of the tree and fails with a
// list of those it cannot map.
func (c *converter) checkNames(root *cnode) error {
	missing := map[string]bool{}
	var visit func(n *cnode)
	visit = func(n *cnode) {
		if !n.dup {
			if _, ok := c.uid(n.di.OwnerString()); !ok {
				missing["owner "+n.di.OwnerString()] = true
			}
			if _, ok := c.gid(n.di.GroupString()); !ok {
				missing["group "+n.di.GroupString()] = true
			}
		}
		for _, k := range n.kids {
			visit(k)
		}
	}
	visit(root)
	if len(missing) == 0 {
		return nil
	}
	var list []string
	for m := range missing {
		list = append(list, m)
	}
	sort.Strings(list)
	return fmt.Errorf("no uid or gid for %s; add them to the passwd and group files, or map them to nobody (%d)",
		strings.Join(list, ", "), nobody)
}

// uid maps an owner name. ok is false if the name is not known and may not
// be mapped to nobody.
func (c *converter) uid(name string) (uint32, bool) {
	if name == "" {
		return 0, true
	}
	if e, ok := c.opts.Passwd[strings.ToUpper(name)]; ok {
		return e.UID, true
	}
	if c.opts.Nobody {
		c.nobody["owner "+name] = true
		return nobody, true
	}
	return 0, false
}

// gid maps a group name through the group file, then through the passwd file
// as the name of a user.
func (c *converter) gid(name string) (uint32, bool) {
	if name == "" {
		return 0, true
	}
	if g, ok := c.opts.Group[strings.ToUpper(name)]; ok {
		return g, true
	}
	if e, ok := c.opts.Passwd[strings.ToUpper(name)]; ok {
		return e.GID, true
	}
	if c.opts.Nobody {
		c.nobody["group "+name] = true
		return nobody, true
	}
	return 0, false
}

// attrsOf converts the attributes of a source inode.
func (c *converter) attrsOf(n *cnode) (attrs, error) {
	uid, ok1 := c.uid(n.di.OwnerString())
	gid, ok2 := c.gid(n.di.GroupString())
	if !ok1 || !ok2 {
		return attrs{}, fmt.Errorf("%s: owner %q or group %q is not mapped", n.path, n.di.OwnerString(), n.di.GroupString())
	}
	return attrs{
		mode: n.di.Mode, uid: uid, gid: gid,
		atime: c.convTime(n.di.ATime), mtime: c.convTime(n.di.MTime), ctime: c.convTime(n.di.CTime),
		codePage: uint32(n.di.CodePage),
	}, nil
}

// convTime converts a format 1 time. It does not fit after January 2038;
// such a time becomes the last one that does.
func (c *converter) convTime(tv TimeV) time.Time {
	if tv.IsZero() {
		return time.Unix(0, 0)
	}
	t := tv.ToGo()
	if t.Unix() > 1<<31-1 {
		c.res.TimesClamped++
	}
	return t
}

// build creates the children of directory n in the new directory dir.
func (c *converter) build(n *cnode, dir uint32) error {
	for _, k := range n.kids {
		pd, err := c.dst.readInode(dir)
		if err != nil {
			return err
		}
		if k.dup {
			ino, ok := c.dstIno[k.ino]
			if !ok {
				// Another name of an object that was skipped.
				c.res.Skipped = append(c.res.Skipped, fmt.Sprintf("%s (type %04X)", k.path, k.di.Mode&IFMT))
				continue
			}
			if err := c.dst.linkEntry(dir, pd, k.name, ino); err != nil {
				return fmt.Errorf("%s: %w", k.path, err)
			}
			c.res.HardLinks++
			continue
		}
		a, err := c.attrsOf(k)
		if err != nil {
			return err
		}
		switch k.di.Mode & IFMT {
		case IFDIR:
			ino, err := c.dst.makeDir(dir, pd, k.name, a)
			if err != nil {
				return fmt.Errorf("%s: %w", k.path, err)
			}
			c.dstIno[k.ino] = ino
			c.dirs = append(c.dirs, dirAttr{ino, a})
			c.res.Dirs++
			if err := c.build(k, ino); err != nil {
				return err
			}
		case IFREG:
			di := k.di
			ino, err := c.dst.makeFile(dir, pd, k.name, a, uint64(di.FileSize),
				func(off uint64, n int) ([]byte, error) { return c.src.readRange(di, off, n) })
			if err != nil {
				return fmt.Errorf("%s: %w", k.path, err)
			}
			c.dstIno[k.ino] = ino
			c.res.Files++
			c.res.Bytes += uint64(di.FileSize)
		case IFLNK:
			target, err := c.src.ReadLink(k.ino)
			if err != nil {
				return fmt.Errorf("%s: %w", k.path, err)
			}
			if len(target) > SymlinkMax {
				return fmt.Errorf("%s: the link target has %d bytes", k.path, len(target))
			}
			if i := indexByte(target, 0); i >= 0 {
				return fmt.Errorf("%s: the link target holds a zero byte", k.path)
			}
			ino, err := c.dst.makeSymlink(dir, pd, k.name, a, target)
			if err != nil {
				return fmt.Errorf("%s: %w", k.path, err)
			}
			c.dstIno[k.ino] = ino
			c.res.Symlinks++
		default:
			c.res.Skipped = append(c.res.Skipped, fmt.Sprintf("%s (type %04X)", k.path, k.di.Mode&IFMT))
		}
	}
	return nil
}

func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}

// readRange returns n bytes of a format 1 inode from offset off; blocks that
// are not allocated read as zeros.
func (img *Image) readRange(di *DiskInode, off uint64, n int) ([]byte, error) {
	out := make([]byte, n)
	bs := uint64(img.blkSize)
	buf := make([]byte, img.blkSize)
	for done := 0; done < n; {
		pos := off + uint64(done)
		in := int(pos % bs)
		chunk := int(bs) - in
		if chunk > n-done {
			chunk = n - done
		}
		sector, err := img.bmap(di, pos/bs)
		if err != nil {
			return nil, err
		}
		if sector != 0 {
			if err := img.ReadSector(sector, buf); err != nil {
				return nil, fmt.Errorf("read sector %d: %w", sector, err)
			}
			copy(out[done:], buf[in:in+chunk])
		}
		done += chunk
	}
	return out, nil
}
