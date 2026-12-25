package ufs

import (
	"fmt"
	"testing"
)

// fsck2 checks a format 2 image without the BSD tools: every fragment is
// either free or belongs to exactly one inode or to the metadata, every
// inode's block count and link count are right, and the counters stored in
// the groups agree with the bitmaps. It reads the image from disk, so it
// sees what a reader would.
func fsck2(t *testing.T, path string) {
	t.Helper()
	f, err := Open2(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	owner := map[uint64]string{}
	claim := func(frag uint64, n uint32, who string) {
		t.Helper()
		for i := uint32(0); i < n; i++ {
			a := frag + uint64(i)
			if a >= f.size {
				t.Fatalf("%s: fragment %d is outside the file system", who, a)
			}
			if o, dup := owner[a]; dup {
				t.Fatalf("fragment %d is in use twice: %s and %s", a, o, who)
			}
			owner[a] = who
		}
	}
	// metadata: boot area and superblock, and per group the superblock
	// copy, the group block, the inodes; group 0 holds the summaries too
	for c := uint32(0); c < f.ncg; c++ {
		base := f.cgbase(c)
		hi := f.cgdmin(c)
		lo := f.cgsblock(c)
		if c == 0 {
			lo = 0
			hi += uint64((f.cssize + f.fsize - 1) / f.fsize)
		}
		if hi > f.cgbase(c)+uint64(f.fpg) || base > lo {
			t.Fatalf("group %d: metadata outside the group", c)
		}
		claim(lo, uint32(hi-lo), fmt.Sprintf("metadata of group %d", c))
	}

	nlinks := map[uint32]int{}
	var usedInodes uint32
	var ndir uint32
	for ino := uint32(1); ino < f.ncg*f.ipg; ino++ {
		c, err := f.cg(ino / f.ipg)
		if err != nil {
			t.Fatal(err)
		}
		inUse := isFree(c.iused, ino%f.ipg)
		d, err := f.readInode(ino)
		if err != nil {
			t.Fatal(err)
		}
		if ino == 1 {
			continue
		}
		if !inUse {
			if d.Mode != 0 {
				t.Errorf("inode %d is free but has mode %o", ino, d.Mode)
			}
			continue
		}
		usedInodes++
		if d.Mode == 0 {
			t.Errorf("inode %d is in use but has no mode", ino)
			continue
		}
		who := fmt.Sprintf("inode %d", ino)
		var sectors uint32
		if d.Mode&IFMT == IFDIR {
			ndir++
		}
		if !f.isFastLink(d) {
			nblk := (d.Size + uint64(f.bsize) - 1) / uint64(f.bsize)
			for lbn := uint64(0); lbn < nblk; lbn++ {
				frag, err := f.bmap(d, lbn)
				if err != nil {
					t.Fatalf("%s: %v", who, err)
				}
				if frag == 0 {
					continue
				}
				n := f.lblkSize(d.Size, lbn) / f.fsize
				claim(uint64(frag), n, who)
				sectors += n * f.fsize / 512
			}
			var tree func(frag uint32, level int)
			tree = func(frag uint32, level int) {
				if frag == 0 {
					return
				}
				claim(uint64(frag), f.frag, who+" (indirect)")
				sectors += f.bsize / 512
				buf := make([]byte, f.bsize)
				if err := f.readAt(buf, f.fragOff(uint64(frag))); err != nil {
					t.Fatal(err)
				}
				if level > 1 {
					for i := uint32(0); i < f.nindir; i++ {
						tree(be.Uint32(buf[i*4:]), level-1)
					}
				}
			}
			for level := 1; level <= 3; level++ {
				tree(d.IB[level-1], level)
			}
		}
		if d.Blocks != sectors {
			t.Errorf("%s: di_blocks %d, counted %d", who, d.Blocks, sectors)
		}
		nlinks[ino] = 0
	}

	// walk the tree for the link counts and the types in the entries
	seen := map[uint32]bool{}
	var walk func(dir, parent uint32, path string)
	walk = func(dir, parent uint32, path string) {
		seen[dir] = true
		ents, err := f.List(dir)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		subdirs := 0
		for i, e := range ents {
			nlinks[e.Ino]++
			if i == 0 && (e.Name != "." || e.Ino != dir) || i == 1 && (e.Name != ".." || e.Ino != parent) {
				t.Errorf("%s: entry %d is %q -> %d", path, i, e.Name, e.Ino)
			}
			if e.Name == "." || e.Name == ".." {
				continue
			}
			d, err := f.readInode(e.Ino)
			if err != nil {
				t.Fatal(err)
			}
			if d.Mode&IFMT == IFDIR {
				subdirs++
				walk(e.Ino, dir, path+"/"+e.Name)
			}
		}
		dd, _ := f.readInode(dir)
		if want := uint16(2 + subdirs); dd.NLink != want {
			t.Errorf("%s: link count %d, want %d", path, dd.NLink, want)
		}
	}
	walk(ffsRootIno, ffsRootIno, "")
	for ino, n := range nlinks {
		d, _ := f.readInode(ino)
		if d.Mode&IFMT == IFDIR {
			continue // counted above, "." and ".." make it 2 + subdirs
		}
		if int(d.NLink) != n {
			t.Errorf("inode %d: link count %d, %d names", ino, d.NLink, n)
		}
		if !seen[ino] && n == 0 {
			t.Errorf("inode %d is in use and has no name", ino)
		}
	}

	// the free map against the owners, and the counters
	var nbfree, nffree, nifree uint64
	for c := uint32(0); c < f.ncg; c++ {
		g, err := f.cg(c)
		if err != nil {
			t.Fatal(err)
		}
		for d := uint32(0); d < g.ndblk; d++ {
			a := f.cgbase(c) + uint64(d)
			_, owned := owner[a]
			if isFree(g.free, d) == owned {
				t.Fatalf("fragment %d: free=%v owned=%v (%s)", a, isFree(g.free, d), owned, owner[a])
			}
		}
		stored := [4]uint32{g.u32(cgNdir), g.u32(cgNbfree), g.u32(cgNifree), g.u32(cgNffree)}
		f.count(g)
		if stored != [4]uint32{g.ndir, g.nbfree, g.nifree, g.nffree} {
			t.Errorf("group %d: stored counters %v, bitmaps say %v", c,
				stored, [4]uint32{g.ndir, g.nbfree, g.nifree, g.nffree})
		}
		nbfree += uint64(g.nbfree)
		nffree += uint64(g.nffree)
		nifree += uint64(g.nifree)
	}
	// an older superblock (no FS_FLAGS_UPDATED) has its totals in the 32-bit
	// fields only, and the checkers look at its tables per cylinder, too
	old := f.sb[sbOldFlags]&ffsFlagsUpdated == 0
	total := func(i int) uint64 {
		if old {
			return uint64(f.sbU32(sbOldCstotal + 4*i))
		}
		return f.sbU64(sbCstotal + 8*i)
	}
	if got := total(1); got != nbfree {
		t.Errorf("superblock counts %d free blocks, groups have %d", got, nbfree)
	}
	if got := total(3); got != nffree {
		t.Errorf("superblock counts %d free fragments, groups have %d", got, nffree)
	}
	if got := total(2); got != nifree {
		t.Errorf("superblock counts %d free inodes, groups have %d", got, nifree)
	}
	if old {
		checkCylinders(t, f)
	}
	if ndir == 0 {
		t.Error("no directories")
	}
}

// checkCylinders compares cg_btot and cg_b, the free blocks of each cylinder,
// with the fragment maps.
func checkCylinders(t *testing.T, f *Image2) {
	t.Helper()
	for c := uint32(0); c < f.ncg; c++ {
		g, err := f.cg(c)
		if err != nil {
			t.Fatal(err)
		}
		want := make([]uint32, f.oldCpg)
		for b := uint32(0); b < g.ndblk/f.frag; b++ {
			if f.blockFree(g, b) == f.frag {
				want[b*f.frag*f.nspf/f.spc]++
			}
		}
		btot, boff := g.u32(cgOldBtotoff), g.u32(cgOldBoff)
		for i, n := range want {
			total := g.u32(int(btot) + 4*i)
			single := uint32(be.Uint16(g.raw[int(boff)+2*i:]))
			if total != n || single != n {
				t.Errorf("group %d cylinder %d: %d and %d free blocks stored, map has %d", c, i, total, single, n)
			}
		}
	}
}
