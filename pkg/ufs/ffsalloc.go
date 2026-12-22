package ufs

import (
	"errors"
	"fmt"
)

// errNoSpace is returned when the image has no room left, errNoInodes when
// it has no inode left.
var (
	errNoSpace  = errors.New("no space left on image")
	errNoInodes = errors.New("no free inodes")
)

// groupOf returns the group a fragment lies in and its offset in the group.
func (f *Image2) groupOf(frag uint32) (uint32, uint32) {
	return frag / f.fpg, frag % f.fpg
}

// allocBlock takes one whole free block. pref is a fragment address the
// block should follow if it is free (0 = none) and prefCg the group to
// start the search in.
func (f *Image2) allocBlock(prefCg uint32, pref uint32) (uint32, error) {
	if pref != 0 {
		if x, d := f.groupOf(pref); x < f.ncg && d%f.frag == 0 {
			c, err := f.cg(x)
			if err != nil {
				return 0, err
			}
			if d+f.frag <= c.ndblk && f.blockFree(c, d/f.frag) == f.frag {
				f.setRun(c, d, f.frag, false)
				return x*f.fpg + d, nil
			}
		}
	}
	for i := uint32(0); i < f.ncg; i++ {
		x := (prefCg + i) % f.ncg
		c, err := f.cg(x)
		if err != nil {
			return 0, err
		}
		if c.nbfree == 0 {
			continue
		}
		nblk := c.ndblk / f.frag // only blocks that lie wholly in the group
		for k := uint32(0); k < nblk; k++ {
			b := (c.bhint + k) % nblk
			if f.blockFree(c, b) == f.frag {
				f.setRun(c, b*f.frag, f.frag, false)
				c.bhint = b + 1
				return x*f.fpg + b*f.frag, nil
			}
		}
	}
	return 0, errNoSpace
}

// allocFrags takes a run of n fragments (n < frag) inside one block. It
// prefers a block that is already partly used and breaks up a free block
// only if there is none.
func (f *Image2) allocFrags(prefCg uint32, n uint32) (uint32, error) {
	if n == f.frag {
		return f.allocBlock(prefCg, 0)
	}
	for i := uint32(0); i < f.ncg; i++ {
		x := (prefCg + i) % f.ncg
		c, err := f.cg(x)
		if err != nil {
			return 0, err
		}
		if c.nffree < n {
			continue
		}
		nblk := (c.ndblk + f.frag - 1) / f.frag
		for k := uint32(0); k < nblk; k++ {
			b := (c.fhint + k) % nblk
			free := f.blockFree(c, b)
			if free < n || free == f.frag {
				continue
			}
			if d, ok := f.findRun(c, b, n); ok {
				f.setRun(c, d, n, false)
				c.fhint = b
				return x*f.fpg + d, nil
			}
		}
	}
	// no partly used block fits: break up a whole one
	frag, err := f.allocBlock(prefCg, 0)
	if err != nil {
		return 0, err
	}
	x, d := f.groupOf(frag)
	c, _ := f.cg(x)
	f.setRun(c, d+n, f.frag-n, true)
	return frag, nil
}

// findRun looks for n free fragments in a row inside block b, preferring
// the shortest run that is long enough.
func (f *Image2) findRun(c *cgroup, b, n uint32) (uint32, bool) {
	best, bestLen := uint32(0), f.frag+1
	run, start := uint32(0), uint32(0)
	for i := uint32(0); i <= f.frag; i++ {
		if i < f.frag && isFree(c.free, b*f.frag+i) {
			if run == 0 {
				start = i
			}
			run++
			continue
		}
		if run >= n && run < bestLen {
			best, bestLen = start, run
		}
		run = 0
	}
	if bestLen > f.frag {
		return 0, false
	}
	return b*f.frag + best, true
}

// freeFrags returns n fragments starting at fragment frag. Freeing a
// fragment that is free is an error: it means two files share it.
func (f *Image2) freeFrags(frag, n uint32) error {
	x, d := f.groupOf(frag)
	if x >= f.ncg {
		return fmt.Errorf("free fragment %d: outside the file system", frag)
	}
	c, err := f.cg(x)
	if err != nil {
		return err
	}
	if d+n > c.ndblk || d/f.frag != (d+n-1)/f.frag {
		return fmt.Errorf("free fragments %d+%d: outside the group or across a block", frag, n)
	}
	for i := d; i < d+n; i++ {
		if isFree(c.free, i) {
			return fmt.Errorf("free fragment %d: already free", x*f.fpg+i)
		}
	}
	f.setRun(c, d, n, true)
	return nil
}

// tryExtend grows a run of oldN fragments at frag to newN fragments in
// place, if the fragments behind it are free and in the same block.
func (f *Image2) tryExtend(frag, oldN, newN uint32) bool {
	x, d := f.groupOf(frag)
	c, err := f.cg(x)
	if err != nil || d/f.frag != (d+newN-1)/f.frag || d+newN > c.ndblk {
		return false
	}
	for i := d + oldN; i < d+newN; i++ {
		if !isFree(c.free, i) {
			return false
		}
	}
	f.setRun(c, d+oldN, newN-oldN, false)
	return true
}

// allocInode takes a free inode, in group prefCg if it can, and clears it.
func (f *Image2) allocInode(prefCg uint32, isDir bool) (uint32, error) {
	for i := uint32(0); i < f.ncg; i++ {
		x := (prefCg + i) % f.ncg
		c, err := f.cg(x)
		if err != nil {
			return 0, err
		}
		if c.nifree == 0 {
			continue
		}
		for k := uint32(0); k < f.ipg; k++ {
			n := (c.ihint + k) % f.ipg
			if isFree(c.iused, n) {
				continue
			}
			setFree(c.iused, n) // "free" here is a set bit: in use
			c.nifree--
			c.ihint = n + 1
			if isDir {
				c.ndir++
			}
			c.dirty = true
			ino := x*f.ipg + n
			if err := f.writeInode(ino, &dinode2{}); err != nil {
				return 0, err
			}
			return ino, nil
		}
	}
	return 0, errNoInodes
}

// freeInode clears an inode and gives it back.
func (f *Image2) freeInode(ino uint32, isDir bool) error {
	x := ino / f.ipg
	c, err := f.cg(x)
	if err != nil {
		return err
	}
	n := ino % f.ipg
	if !isFree(c.iused, n) {
		return fmt.Errorf("free inode %d: not in use", ino)
	}
	if err := f.writeInode(ino, &dinode2{}); err != nil {
		return err
	}
	clrFree(c.iused, n)
	c.nifree++
	if isDir && c.ndir > 0 {
		c.ndir--
	}
	c.dirty = true
	return nil
}
