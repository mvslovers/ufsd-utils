package ufs

import (
	"crypto/rand"
	"fmt"
	"os"
	"time"
)

// Defaults of a new format 2 image (the result of the UFS1 spike).
const (
	defaultFragSize      = 1024
	defaultBytesPerInode = 8192
	defaultGroupSize     = 16 << 20
	defaultMinFree       = 5
)

func howmany(x, y uint64) uint64 { return (x + y - 1) / y }
func roundup(x, y uint64) uint64 { return howmany(x, y) * y }
func log2u(n uint32) uint32 {
	var s uint32
	for ; n > 1; n >>= 1 {
		s++
	}
	return s
}

// cgSizeFor is the size of the maps of a group, as CGSIZE() of NetBSD's
// fs.h gives it with one cylinder per group and no cluster maps.
func cgSizeFor(ipg, fpg uint64) uint64 {
	return 176 + 4 + // struct cg and the int32 CGSIZE adds
		4 + 2 + // btot and boff of one cylinder
		howmany(ipg, 8) + howmany(fpg, 8)
}

// geometry is the layout of a new image.
type geometry struct {
	bsize, fsize, frag     uint64
	size                   uint64 // fragments
	sblkno, cblkno         uint64
	iblkno, dblkno         uint64
	ipg, fpg, ncg          uint64
	cgsize, cssize, sbsize uint64
}

// planGeometry works out the layout the way NetBSD's makefs does, with
// groups of at most groupBytes.
func planGeometry(sizeBytes int64, bsize, fsize, density, groupBytes uint32) (*geometry, error) {
	g := &geometry{bsize: uint64(bsize), fsize: uint64(fsize), frag: uint64(bsize / fsize)}
	g.size = uint64(sizeBytes) / g.bsize * g.frag
	inopb := g.bsize / ffsInodeLen
	inopf := inopb / g.frag

	g.sblkno = roundup(howmany(ffsSBOff+8192, g.fsize), g.frag)
	g.cblkno = g.sblkno + roundup(howmany(8192, g.fsize), g.frag)
	g.iblkno = g.cblkno + g.frag

	dens := uint64(density)
	var fragsperinode, minfpg uint64
	for {
		fragsperinode = dens / g.fsize
		if fragsperinode < 1 {
			fragsperinode = 1
		}
		minfpg = fragsperinode * inopb
		if minfpg > g.size {
			minfpg = g.size
		}
		g.ipg = inopb
		g.fpg = roundup(g.iblkno+g.ipg/inopf, g.frag)
		if g.fpg < minfpg {
			g.fpg = minfpg
		}
		g.ipg = roundup(howmany(g.fpg, fragsperinode), inopb)
		g.fpg = roundup(g.iblkno+g.ipg/inopf, g.frag)
		if g.fpg < minfpg {
			g.fpg = minfpg
		}
		g.ipg = roundup(howmany(g.fpg, fragsperinode), inopb)
		if cgSizeFor(g.ipg, g.fpg) < g.bsize {
			break
		}
		if dens <= g.fsize {
			return nil, fmt.Errorf("image too small for the inode density")
		}
		dens -= g.fsize
	}

	maxblkspercg := uint64(groupBytes) / g.fsize
	if maxblkspercg == 0 || maxblkspercg >= g.size {
		maxblkspercg = g.size - 1
	}
	for ; g.fpg < maxblkspercg; g.fpg += g.frag {
		g.ipg = roundup(howmany(g.fpg, fragsperinode), inopb)
		if g.size/g.fpg < 1 {
			break
		}
		if cgSizeFor(g.ipg, g.fpg) < g.bsize {
			continue
		}
		if cgSizeFor(g.ipg, g.fpg) == g.bsize {
			break
		}
		g.fpg -= g.frag
		g.ipg = roundup(howmany(g.fpg, fragsperinode), inopb)
		break
	}
	g.ipg = roundup(howmany(g.fpg, fragsperinode), inopb)

	// the last group must be big enough to be worth having
	for {
		g.ncg = howmany(g.size, g.fpg)
		lastmin := roundup(g.iblkno+g.ipg/inopf, g.frag)
		if g.size < lastmin {
			return nil, fmt.Errorf("image too small: %d bytes, the smallest is %d", sizeBytes, lastmin*g.fsize)
		}
		if g.size%g.fpg >= lastmin || g.size%g.fpg == 0 {
			break
		}
		g.fpg -= g.frag
		g.ipg = roundup(howmany(g.fpg, fragsperinode), inopb)
	}
	if g.ipg > 32767 {
		return nil, fmt.Errorf("%d inodes per group do not fit the group block; use a larger --bytes-per-inode", g.ipg)
	}
	g.cgsize = roundup(cgSizeFor(g.ipg, g.fpg), g.fsize)
	g.dblkno = g.iblkno + g.ipg/inopf
	g.cssize = roundup(g.ncg*16, g.fsize)
	g.sbsize = roundup(ffsSBLen, g.fsize)
	if g.sbsize > 8192 {
		g.sbsize = 8192
	}
	return g, nil
}

// checkCreate2Options applies the defaults to the block size, fragment size,
// inode density and group size of o and refuses the combinations Create2
// cannot lay out. Convert calls it before it plans anything.
func checkCreate2Options(o CreateOptions) (bsize, fsize, density, groupBytes uint32, err error) {
	bsize = o.BlockSize
	if bsize == 0 {
		bsize = DefaultBlockSize
	}
	if bsize != 4096 && bsize != 8192 {
		return 0, 0, 0, 0, fmt.Errorf("invalid block size %d for format 2 (must be 4096 or 8192)", bsize)
	}
	fsize = o.FragSize
	if fsize == 0 {
		fsize = defaultFragSize
	}
	if !isPow2(fsize) || fsize < 512 || fsize > bsize || bsize/fsize > ffsMaxFrag {
		return 0, 0, 0, 0, fmt.Errorf("invalid fragment size %d for block size %d (a power of two from %d to %d)",
			fsize, bsize, max(512, bsize/ffsMaxFrag), bsize)
	}
	density = o.BytesPerInode
	if density == 0 {
		density = defaultBytesPerInode
	}
	groupBytes = o.GroupSize
	if groupBytes == 0 {
		groupBytes = defaultGroupSize
	}
	if groupBytes < 2*bsize {
		return 0, 0, 0, 0, fmt.Errorf("group size %d is too small", groupBytes)
	}
	return bsize, fsize, density, groupBytes, nil
}

// Create2 creates and formats a format 2 image of at most sizeBytes (a
// whole number of blocks) and opens it.
func Create2(path string, sizeBytes int64, o CreateOptions) (*Image2, error) {
	bsize, fsize, density, groupBytes, err := checkCreate2Options(o)
	if err != nil {
		return nil, err
	}
	if sizeBytes < int64(bsize)*8 {
		return nil, fmt.Errorf("image too small: need at least %d bytes", 8*bsize)
	}
	if sizeBytes/int64(fsize) >= 1<<31 {
		return nil, fmt.Errorf("image too large: format 2 addresses at most 2^31 fragments")
	}
	g, err := planGeometry(sizeBytes, bsize, fsize, density, groupBytes)
	if err != nil {
		return nil, err
	}

	file, err := os.Create(path)
	if err != nil {
		return nil, fmt.Errorf("create %s: %w", path, err)
	}
	fail := func(err error) (*Image2, error) {
		file.Close()
		os.Remove(path)
		return nil, err
	}
	if err := file.Truncate(int64(g.size * g.fsize)); err != nil {
		return fail(fmt.Errorf("truncate: %w", err))
	}

	now := time.Now()
	f := &Image2{file: file, path: path, now: time.Now}
	f.sb = f.buildSuperblock(g, now, o)
	buf := make([]byte, g.sbsize)
	copy(buf, f.sb)
	if err := f.writeAt(buf, ffsSBOff); err != nil {
		return fail(err)
	}
	if err := f.load(); err != nil {
		return fail(err)
	}
	for c := uint32(0); c < f.ncg; c++ {
		if err := f.writeAt(f.initialGroup(c, g, now), f.fragOff(f.cgtod(c))); err != nil {
			return fail(err)
		}
		cg, err := f.cg(c)
		if err != nil {
			return fail(err)
		}
		cg.dirty = true
	}
	if err := f.createRoot(o.UID, o.GID); err != nil {
		return fail(err)
	}
	if err := f.Flush(); err != nil {
		return fail(err)
	}
	return f, nil
}

func (f *Image2) buildSuperblock(g *geometry, now time.Time, o CreateOptions) []byte {
	sb := make([]byte, ffsSBLen)
	put := func(off int, v int64) { be.PutUint32(sb[off:], uint32(v)) }
	put64 := func(off int, v int64) { be.PutUint64(sb[off:], uint64(v)) }

	csfrags := howmany(g.cssize, g.fsize)
	dsize := g.size - g.sblkno - g.ncg*(g.dblkno-g.sblkno)
	nbfree := dsize/g.frag - howmany(csfrags, g.frag)
	nffree := g.size%g.frag + 0
	if csfrags%g.frag > 0 {
		nffree += g.frag - csfrags%g.frag
	}
	nifree := g.ncg*g.ipg - ffsRootIno
	dsize -= csfrags
	nspf := g.fsize / 512
	spc := g.fpg * nspf // one cylinder per group
	inopb := g.bsize / ffsInodeLen

	put(sbSblkno, int64(g.sblkno))
	put(sbCblkno, int64(g.cblkno))
	put(sbIblkno, int64(g.iblkno))
	put(sbDblkno, int64(g.dblkno))
	put(sbOldCgoffset, 0)
	put(sbOldCgmask, -1)
	put(sbOldTime, now.Unix())
	put(sbOldSize, int64(g.size))
	put(sbOldDsize, int64(dsize))
	put(sbNcg, int64(g.ncg))
	put(sbBsize, int64(g.bsize))
	put(sbFsize, int64(g.fsize))
	put(sbFrag, int64(g.frag))
	put(sbMinfree, defaultMinFree)
	put(sbOldRps, 60)
	put(sbBmask, -int64(g.bsize))
	put(sbFmask, -int64(g.fsize))
	put(sbBshift, int64(log2u(uint32(g.bsize))))
	put(sbFshift, int64(log2u(uint32(g.fsize))))
	put(sbMaxcontig, 1)
	put(sbMaxbpg, int64(g.bsize/4))
	put(sbFragshift, int64(log2u(uint32(g.frag))))
	put(sbFsbtodb, int64(log2u(uint32(nspf))))
	put(sbSbsize, int64(g.sbsize))
	put(sbNindir, int64(g.bsize/4))
	put(sbInopb, int64(inopb))
	put(sbOldNspf, int64(nspf))
	put(sbOptim, 0)
	put(sbOldNpsect, int64(spc))
	put(sbOldInterlv, 1)
	put(sbOldTrkskew, 0)
	put(sbID, now.Unix())
	var r [4]byte
	rand.Read(r[:])
	copy(sb[sbID+4:], r[:])
	put(sbOldCsaddr, int64(g.dblkno))
	put(sbCssize, int64(g.cssize))
	put(sbCgsize, int64(g.cgsize))
	put(sbOldNsect, int64(spc))
	put(sbOldSpc, int64(spc))
	put(sbOldNcyl, int64(g.ncg))
	put(sbOldCpg, 1)
	put(sbIpg, int64(g.ipg))
	put(sbFpg, int64(g.fpg))
	put(sbOldCstotal+4, int64(nbfree))
	put(sbOldCstotal+8, int64(nifree))
	put(sbOldCstotal+12, int64(nffree))
	sb[sbClean] = 1
	sb[sbOldFlags] = ffsFlagsUpdated
	put(sbMaxbsize, int64(g.bsize))
	put64(sbSblockloc, ffsSBOff)
	put64(sbCstotal+8, int64(nbfree))
	put64(sbCstotal+16, int64(nifree))
	put64(sbCstotal+24, int64(nffree))
	put64(sbTime, now.Unix())
	put64(sbSize, int64(g.size))
	put64(sbDsize, int64(dsize))
	put64(sbCsaddr, int64(g.dblkno))
	put(sbAvgfilesize, 16384)
	put(sbAvgfpdir, 64)
	put(sbMaxsymlink, ffsMaxSymlink)
	put(sbOldInodefmt, ffsInodeFmt44)
	maxfile := g.bsize*ffsNDAddr - 1
	sizepb := g.bsize
	for i := 0; i < ffsNIAddr; i++ {
		sizepb *= g.bsize / 4
		maxfile += sizepb
	}
	put64(sbMaxfilesize, int64(maxfile))
	put64(sbQbmask, int64(g.bsize-1))
	put64(sbQfmask, int64(g.fsize-1))
	put(sbOldPostblf, 1)
	put(sbOldNrpos, 1)
	put(ffsMagicOff, ffsMagic)
	return sb
}

// initialGroup builds the block of cylinder group c: all of its fragments
// that hold no metadata are free. The counters and tables are filled in
// when the group is written.
func (f *Image2) initialGroup(c uint32, g *geometry, now time.Time) []byte {
	raw := make([]byte, g.cgsize)
	put := func(off int, v int64) { be.PutUint32(raw[off:], uint32(v)) }
	cbase := uint64(c) * g.fpg
	dmax := cbase + g.fpg
	if dmax > g.size {
		dmax = g.size
	}
	ndblk := dmax - cbase
	put(4, ffsCGMagic)
	put(cgOldTime, now.Unix())
	put(cgCgx, int64(c))
	ncyl := int64(1)
	be.PutUint16(raw[cgOldNcyl:], uint16(ncyl))
	be.PutUint16(raw[cgOldNiblk:], uint16(g.ipg))
	put(cgNdblk, int64(ndblk))
	btot := ffsCGHdr
	boff := btot + 4
	iused := boff + 2
	free := iused + int(howmany(g.ipg, 8))
	put(cgOldBtotoff, int64(btot))
	put(cgOldBoff, int64(boff))
	put(cgIusedoff, int64(iused))
	put(cgFreeoff, int64(free))
	put(cgNextfree, int64(free)+int64(howmany(g.fpg, 8)))

	fm := raw[free:]
	lo := uint64(0)
	if c > 0 {
		lo = 0 // below the superblock copy of every group but the first is data
	} else {
		lo = g.sblkno
	}
	dupper := g.dblkno
	if c == 0 {
		dupper += howmany(g.cssize, g.fsize)
	}
	for d := lo; d < g.sblkno; d++ {
		setFree(fm, uint32(d))
	}
	for d := dupper; d < ndblk; d++ {
		setFree(fm, uint32(d))
	}
	if c == 0 {
		raw[iused] |= 3 // inodes 0 and 1
	}
	return raw
}

// createRoot makes the root directory.
func (f *Image2) createRoot(uid, gid uint32) error {
	c, err := f.cg(0)
	if err != nil {
		return err
	}
	setFree(c.iused, ffsRootIno)
	c.nifree--
	c.ndir++
	c.dirty = true
	d := &dinode2{Mode: IFDIR | 0755, NLink: 2, UID: uid, GID: gid}
	d.setTimes(f.now())
	return f.initDir(ffsRootIno, d, ffsRootIno)
}
