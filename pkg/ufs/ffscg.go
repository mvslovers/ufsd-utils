package ufs

import (
	"fmt"
	"math/bits"
)

// cgroup is one cylinder group block, kept as stored. iused and free alias
// raw: a set bit in iused is an inode in use, a set bit in free is a free
// fragment.
type cgroup struct {
	x     uint32
	raw   []byte
	iused []byte
	free  []byte
	ndblk uint32 // fragments in this group, metadata included

	// live counters, derived from the bitmaps; the stored ones are rewritten
	// from the bitmaps when the group is written
	nbfree, nffree, nifree uint32
	ndir                   uint32

	dirty               bool
	bhint, fhint, ihint uint32 // where the last search ended
}

func (c *cgroup) u32(off int) uint32       { return be.Uint32(c.raw[off:]) }
func (c *cgroup) setU32(off int, v uint32) { be.PutUint32(c.raw[off:], v) }

func isFree(m []byte, i uint32) bool { return m[i>>3]&(1<<(i&7)) != 0 }
func setFree(m []byte, i uint32)     { m[i>>3] |= 1 << (i & 7) }
func clrFree(m []byte, i uint32)     { m[i>>3] &^= 1 << (i & 7) }

// cg returns group x, reading it on first use.
func (f *Image2) cg(x uint32) (*cgroup, error) {
	if x >= f.ncg {
		return nil, fmt.Errorf("cylinder group %d does not exist", x)
	}
	if c := f.cgs[x]; c != nil {
		return c, nil
	}
	raw := make([]byte, f.cgsize)
	if err := f.readAt(raw, f.fragOff(f.cgtod(x))); err != nil {
		return nil, fmt.Errorf("read cylinder group %d: %w", x, err)
	}
	c := &cgroup{x: x, raw: raw}
	if c.u32(4) != ffsCGMagic {
		return nil, fmt.Errorf("cylinder group %d: bad magic %08X", x, c.u32(4))
	}
	if c.u32(cgCgx) != x {
		return nil, fmt.Errorf("cylinder group %d claims to be %d", x, c.u32(cgCgx))
	}
	iu, fr := int(c.u32(cgIusedoff)), int(c.u32(cgFreeoff))
	ni, nf := int(f.ipg/8), int((f.fpg+7)/8)
	if iu < ffsCGHdr || fr < ffsCGHdr || iu+ni > len(raw) || fr+nf > len(raw) {
		return nil, fmt.Errorf("cylinder group %d: maps outside the block", x)
	}
	c.iused = raw[iu : iu+ni]
	c.free = raw[fr : fr+nf]
	c.ndblk = c.u32(cgNdblk)
	if c.ndblk > f.fpg {
		return nil, fmt.Errorf("cylinder group %d: %d fragments", x, c.ndblk)
	}
	c.ndir = c.u32(cgNdir)
	f.count(c)
	f.cgs[x] = c
	return c, nil
}

// blockFree returns how many fragments of block b of the group are free.
func (f *Image2) blockFree(c *cgroup, b uint32) uint32 {
	n := uint32(0)
	base := b * f.frag
	for i := uint32(0); i < f.frag; i++ {
		if isFree(c.free, base+i) {
			n++
		}
	}
	return n
}

// count derives the live counters from the bitmaps.
func (f *Image2) count(c *cgroup) {
	c.nbfree, c.nffree = 0, 0
	nblk := (c.ndblk + f.frag - 1) / f.frag
	for b := uint32(0); b < nblk; b++ {
		switch n := f.blockFree(c, b); {
		case n == f.frag:
			c.nbfree++
		case n > 0:
			c.nffree += n
		}
	}
	used := uint32(0)
	for _, b := range c.iused {
		used += uint32(bits.OnesCount8(b))
	}
	c.nifree = f.ipg - used
}

// account moves the counters across a change of block b: call it with the
// state before (sign -1) and after (sign +1).
func (f *Image2) account(c *cgroup, b uint32, add bool) {
	n := f.blockFree(c, b)
	switch {
	case n == f.frag:
		if add {
			c.nbfree++
		} else {
			c.nbfree--
		}
	case n > 0:
		if add {
			c.nffree += n
		} else {
			c.nffree -= n
		}
	}
}

// setRun marks n fragments starting at fragment d of the group free or used.
func (f *Image2) setRun(c *cgroup, d, n uint32, free bool) {
	b := d / f.frag
	f.account(c, b, false)
	for i := d; i < d+n; i++ {
		if free {
			setFree(c.free, i)
		} else {
			clrFree(c.free, i)
		}
	}
	f.account(c, b, true)
	c.dirty = true
}

// recompute rewrites the counters and tables stored in the group block from
// its bitmaps.
func (f *Image2) recompute(c *cgroup) {
	f.count(c)
	raw := c.raw
	for i := 0; i < ffsMaxFrag; i++ {
		c.setU32(cgFrsum+4*i, 0)
	}
	btot := int(c.u32(cgOldBtotoff))
	boff := int(c.u32(cgOldBoff))
	ncyl := int(f.oldCpg)
	if ncyl < 1 {
		ncyl = 1
	}
	for i := 0; i < ncyl && btot+4*i+4 <= len(raw); i++ {
		c.setU32(btot+4*i, 0)
	}
	for i := 0; i < ncyl && boff+2*i+2 <= len(raw); i++ {
		be.PutUint16(raw[boff+2*i:], 0)
	}
	nblk := (c.ndblk + f.frag - 1) / f.frag
	for b := uint32(0); b < nblk; b++ {
		n := f.blockFree(c, b)
		if n == f.frag {
			cn := int(uint64(b*f.frag) * uint64(f.nspf) / uint64(f.spc))
			if cn >= ncyl {
				cn = ncyl - 1
			}
			if btot+4*cn+4 <= len(raw) {
				c.setU32(btot+4*cn, c.u32(btot+4*cn)+1)
			}
			if boff+2*cn+2 <= len(raw) {
				be.PutUint16(raw[boff+2*cn:], be.Uint16(raw[boff+2*cn:])+1)
			}
			continue
		}
		// runs of free fragments inside a block that is not wholly free
		run := uint32(0)
		for i := uint32(0); i <= f.frag; i++ {
			if i < f.frag && isFree(c.free, b*f.frag+i) {
				run++
				continue
			}
			if run > 0 {
				o := cgFrsum + 4*int(run)
				c.setU32(o, c.u32(o)+1)
				run = 0
			}
		}
	}
	c.setU32(cgNdir, c.ndir)
	c.setU32(cgNbfree, c.nbfree)
	c.setU32(cgNifree, c.nifree)
	c.setU32(cgNffree, c.nffree)
	if f.contigsumsize > 0 {
		f.recomputeClusters(c, nblk)
	}
}

// recomputeClusters rewrites the cluster map and the cluster summary.
func (f *Image2) recomputeClusters(c *cgroup, nblk uint32) {
	sumOff, mapOff := int(c.u32(cgClusterSum)), int(c.u32(cgClusterOff))
	nb := int(c.u32(cgNclusterbl))
	if sumOff == 0 || mapOff == 0 {
		return
	}
	// entry 0 of the sum array is unused and shares its bytes with the end
	// of the fragment map: leave it alone
	for i := 1; i <= int(f.contigsumsize); i++ {
		c.setU32(sumOff+4*i, 0)
	}
	for i := 0; i < (nb+7)/8; i++ {
		c.raw[mapOff+i] = 0
	}
	run := uint32(0)
	flush := func() {
		if run == 0 {
			return
		}
		if run > f.contigsumsize {
			run = f.contigsumsize
		}
		c.setU32(sumOff+4*int(run), c.u32(sumOff+4*int(run))+1)
		run = 0
	}
	for b := uint32(0); b < uint32(nb); b++ {
		if b < nblk && f.blockFree(c, b) == f.frag {
			c.raw[mapOff+int(b>>3)] |= 1 << (b & 7)
			run++
		} else {
			flush()
		}
	}
	flush()
}

// Flush writes every changed cylinder group, the group summaries and the
// superblock with its copies.
func (f *Image2) Flush() error {
	if f.readOnly {
		return nil
	}
	changed := f.dirtyCS
	for _, c := range f.cgs {
		if c == nil || !c.dirty {
			continue
		}
		changed = true
		f.recompute(c)
		if err := f.writeAt(c.raw, f.fragOff(f.cgtod(c.x))); err != nil {
			return fmt.Errorf("write cylinder group %d: %w", c.x, err)
		}
		e := f.cs[c.x*16:]
		be.PutUint32(e[0:], c.ndir)
		be.PutUint32(e[4:], c.nbfree)
		be.PutUint32(e[8:], c.nifree)
		be.PutUint32(e[12:], c.nffree)
		c.dirty = false
	}
	if !changed {
		return nil
	}
	f.dirtyCS = false

	var ndir, nbfree, nifree, nffree uint64
	for x := uint32(0); x < f.ncg; x++ {
		e := f.cs[x*16:]
		ndir += uint64(be.Uint32(e[0:]))
		nbfree += uint64(be.Uint32(e[4:]))
		nifree += uint64(be.Uint32(e[8:]))
		nffree += uint64(be.Uint32(e[12:]))
	}
	now := uint64(f.now().Unix())
	if f.wide {
		f.sbSet64(sbCstotal, ndir)
		f.sbSet64(sbCstotal+8, nbfree)
		f.sbSet64(sbCstotal+16, nifree)
		f.sbSet64(sbCstotal+24, nffree)
		f.sbSet64(sbTime, now)
	}
	f.sbSet32(sbOldCstotal, uint32(ndir))
	f.sbSet32(sbOldCstotal+4, uint32(nbfree))
	f.sbSet32(sbOldCstotal+8, uint32(nifree))
	f.sbSet32(sbOldCstotal+12, uint32(nffree))
	f.sbSet32(sbOldTime, uint32(now))

	if err := f.writeAt(f.cs, f.fragOff(uint64(f.csaddr))); err != nil {
		return fmt.Errorf("write cylinder group summaries: %w", err)
	}
	sbsize := int(f.sbU32(sbSbsize))
	if sbsize < ffsSBLen || sbsize > 8192 {
		sbsize = ffsSBLen
	}
	buf := make([]byte, sbsize)
	copy(buf, f.sb)
	if err := f.writeAt(buf, ffsSBOff); err != nil {
		return fmt.Errorf("write superblock: %w", err)
	}
	for x := uint32(0); x < f.ncg; x++ {
		if err := f.writeAt(buf, f.fragOff(f.cgsblock(x))); err != nil {
			return fmt.Errorf("write superblock copy %d: %w", x, err)
		}
	}
	return nil
}
