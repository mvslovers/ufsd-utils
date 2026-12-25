package ufs

// Format 2 is the 4.4BSD fast file system in its UFS1 form, stored
// big-endian: the format NetBSD's makefs writes with "-B be -o version=1" and
// fsck_ffs checks. Names are stored as UFSD receives them, in EBCDIC, "." and
// ".." included, as UFSD writes them itself. fsck_ffs wants those two in
// ASCII, so it is run on a copy with the dots turned. The reader takes either
// form, so images of earlier builds, which have ASCII dots, still open.
//
// The superblock and the cylinder group blocks are kept as the bytes they
// were read in, and the fields this package uses are read and written at
// their offsets in struct fs and struct cg of NetBSD's sys/ufs/ffs/fs.h
// (64-bit layout, 1376 and 168 bytes). Fields the package does not know are
// left alone, so an image from another tool keeps what that tool wrote.
// Everything a check computes (free counts, fragment runs, cylinder totals,
// cluster maps) is recomputed from the bitmaps when a group is written, so
// the counters cannot drift.
//
// There are two forms of the superblock, told apart by FS_FLAGS_UPDATED, as
// NetBSD, UFSD and UFSFSCK do. makefs and this package set the flag and keep
// size, data size, summary address, time and totals in the 64-bit fields.
// UFSD's UFSFMT leaves it clear and has them in the 32-bit fields only; such
// an image is written back in the same form.

import (
	"fmt"
	"os"
	"time"
)

const (
	ffsMagic        = 0x00011954
	ffsMagicSwapped = 0x54190100
	ffsSBOff        = 8192 // SBLOCK_UFS1: byte offset of the superblock
	ffsMagicOff     = 1372 // fs_magic, relative to the superblock
	ffsSBLen        = 1376 // sizeof(struct fs)
	ffsCGMagic      = 0x090255
	ffsCGHdr        = 168 // offsetof(struct cg, cg_space)
	ffsNDAddr       = 12
	ffsNIAddr       = 3
	ffsRootIno      = 2
	ffsDirBlk       = 512 // directories grow in chunks of this size
	ffsMaxFrag      = 8
	ffsMaxSymlink   = 60 // UFS1_MAXSYMLINKLEN: shorter links live in the inode
	ffsMaxName      = 255
	ffsInodeFmt44   = 2 // FS_44INODEFMT
	ffsFlagsUpdated = 0x80
	ffsMinBlock     = 4096
	ffsMaxBlock     = 8192
)

// Offsets in struct fs.
const (
	sbSblkno      = 8
	sbCblkno      = 12
	sbIblkno      = 16
	sbDblkno      = 20
	sbOldCgoffset = 24
	sbOldCgmask   = 28
	sbOldTime     = 32
	sbOldSize     = 36
	sbOldDsize    = 40
	sbNcg         = 44
	sbBsize       = 48
	sbFsize       = 52
	sbFrag        = 56
	sbMinfree     = 60
	sbOldRotdelay = 64
	sbOldRps      = 68
	sbBmask       = 72
	sbFmask       = 76
	sbBshift      = 80
	sbFshift      = 84
	sbMaxcontig   = 88
	sbMaxbpg      = 92
	sbFragshift   = 96
	sbFsbtodb     = 100
	sbSbsize      = 104
	sbNindir      = 116
	sbInopb       = 120
	sbOldNspf     = 124
	sbOptim       = 128
	sbOldNpsect   = 132
	sbOldInterlv  = 136
	sbOldTrkskew  = 140
	sbID          = 144
	sbOldCsaddr   = 152
	sbCssize      = 156
	sbCgsize      = 160
	sbOldNsect    = 168
	sbOldSpc      = 172
	sbOldNcyl     = 176
	sbOldCpg      = 180
	sbIpg         = 184
	sbFpg         = 188
	sbOldCstotal  = 192 // 4 x int32: ndir, nbfree, nifree, nffree
	sbFmod        = 208
	sbClean       = 209
	sbRonly       = 210
	sbOldFlags    = 211
	sbVolname     = 680
	sbMaxbsize    = 860
	sbSblockloc   = 1000
	sbCstotal     = 1008 // 4 x int64
	sbTime        = 1072
	sbSize        = 1080
	sbDsize       = 1088
	sbCsaddr      = 1096
	sbAvgfilesize = 1196
	sbAvgfpdir    = 1200
	sbFlags       = 1312
	sbContigsum   = 1316
	sbMaxsymlink  = 1320
	sbOldInodefmt = 1324
	sbMaxfilesize = 1328
	sbQbmask      = 1336
	sbQfmask      = 1344
	sbOldPostblf  = 1356
	sbOldNrpos    = 1360
)

// Offsets in struct cg.
const (
	cgOldTime    = 8
	cgCgx        = 12
	cgOldNcyl    = 16
	cgOldNiblk   = 18
	cgNdblk      = 20
	cgNdir       = 24
	cgNbfree     = 28
	cgNifree     = 32
	cgNffree     = 36
	cgRotor      = 40
	cgFrotor     = 44
	cgIrotor     = 48
	cgFrsum      = 52
	cgOldBtotoff = 84
	cgOldBoff    = 88
	cgIusedoff   = 92
	cgFreeoff    = 96
	cgNextfree   = 100
	cgClusterSum = 104
	cgClusterOff = 108
	cgNclusterbl = 112
	cgNiblk      = 116
	cgInitediblk = 120
)

// Directory entry types (d_type).
const (
	dtUnknown = 0
	dtDir     = 4
	dtReg     = 8
	dtLnk     = 10
)

// Image2 is an open format 2 (UFS1) image.
type Image2 struct {
	file     *os.File
	path     string
	readOnly bool

	sb   []byte // struct fs as stored
	wide bool   // FS_FLAGS_UPDATED: the 64-bit fields are the valid ones

	bsize, fsize, frag uint32
	fragshift          uint32
	ncg, ipg, fpg      uint32
	inopb, nindir      uint32
	sblkno, cblkno     uint32
	iblkno, dblkno     uint32
	cgsize, cssize     uint32
	csaddr             uint32
	size               uint64 // fragments in the file system
	contigsumsize      uint32
	nspf, spc, oldCpg  uint32
	cgoffset, cgmask   uint32
	cs                 []byte // the cylinder group summary area, 16 bytes per group
	cgs                []*cgroup
	dirtyCS            bool
	batch              bool // no write-back after every operation
	now                func() time.Time
}

func (f *Image2) sbU32(off int) uint32      { return be.Uint32(f.sb[off:]) }
func (f *Image2) sbSet32(off int, v uint32) { be.PutUint32(f.sb[off:], v) }
func (f *Image2) sbU64(off int) uint64      { return be.Uint64(f.sb[off:]) }
func (f *Image2) sbSet64(off int, v uint64) { be.PutUint64(f.sb[off:], v) }

// Open2 opens a format 2 image.
func Open2(path string, readOnly bool) (*Image2, error) {
	flag := os.O_RDWR
	if readOnly {
		flag = os.O_RDONLY
	}
	file, err := os.OpenFile(path, flag, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	f := &Image2{file: file, path: path, readOnly: readOnly, now: time.Now}
	if err := f.load(); err != nil {
		file.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return f, nil
}

func (f *Image2) load() error {
	f.sb = make([]byte, ffsSBLen)
	if _, err := f.file.ReadAt(f.sb, ffsSBOff); err != nil {
		return fmt.Errorf("read superblock: %w", err)
	}
	switch f.sbU32(ffsMagicOff) {
	case ffsMagic:
	case ffsMagicSwapped:
		return fmt.Errorf("little-endian UFS1 image; format 2 is big-endian")
	default:
		return fmt.Errorf("not a UFS1 image (magic %08X)", f.sbU32(ffsMagicOff))
	}
	if int32(f.sbU32(sbOldInodefmt)) != ffsInodeFmt44 {
		return fmt.Errorf("unsupported inode format %d (only the 4.4BSD format)", int32(f.sbU32(sbOldInodefmt)))
	}
	f.bsize = f.sbU32(sbBsize)
	f.fsize = f.sbU32(sbFsize)
	f.frag = f.sbU32(sbFrag)
	f.ncg = f.sbU32(sbNcg)
	f.ipg = f.sbU32(sbIpg)
	f.fpg = f.sbU32(sbFpg)
	f.inopb = f.sbU32(sbInopb)
	f.nindir = f.sbU32(sbNindir)
	f.sblkno = f.sbU32(sbSblkno)
	f.cblkno = f.sbU32(sbCblkno)
	f.iblkno = f.sbU32(sbIblkno)
	f.dblkno = f.sbU32(sbDblkno)
	f.cgsize = f.sbU32(sbCgsize)
	f.cssize = f.sbU32(sbCssize)
	f.wide = f.sb[sbOldFlags]&ffsFlagsUpdated != 0
	f.csaddr = uint32(f.sbField(sbCsaddr, sbOldCsaddr))
	f.size = f.sbField(sbSize, sbOldSize)
	f.fragshift = f.sbU32(sbFragshift)
	f.contigsumsize = f.sbU32(sbContigsum)
	f.nspf = f.sbU32(sbOldNspf)
	f.spc = f.sbU32(sbOldSpc)
	f.oldCpg = f.sbU32(sbOldCpg)
	f.cgoffset = f.sbU32(sbOldCgoffset)
	f.cgmask = f.sbU32(sbOldCgmask)

	if !isPow2(f.bsize) || !isPow2(f.fsize) || f.bsize < ffsMinBlock || f.bsize > 65536 ||
		f.fsize < 512 || f.fsize > f.bsize || f.frag != f.bsize/f.fsize || f.frag > ffsMaxFrag {
		return fmt.Errorf("unsupported block size %d / fragment size %d", f.bsize, f.fsize)
	}
	if f.nindir != f.bsize/4 || f.inopb != f.bsize/ffsInodeLen {
		return fmt.Errorf("inconsistent superblock (nindir %d, inopb %d)", f.nindir, f.inopb)
	}
	if f.ncg == 0 || f.fpg == 0 || f.ipg == 0 || f.ipg%f.inopb != 0 || f.fpg%f.frag != 0 ||
		f.cgsize == 0 || f.cgsize > f.bsize || uint64(f.ncg)*uint64(f.fpg) < f.size {
		return fmt.Errorf("inconsistent superblock (ncg %d, fpg %d, ipg %d)", f.ncg, f.fpg, f.ipg)
	}
	// UFSFMT leaves the location 0
	if loc := f.sbU64(sbSblockloc); loc != 0 && loc != ffsSBOff {
		return fmt.Errorf("superblock location %d is not the standard one", loc)
	}
	if st, err := f.file.Stat(); err == nil && uint64(st.Size()) < f.size*uint64(f.fsize) {
		return fmt.Errorf("image file is %d bytes, file system needs %d", st.Size(), f.size*uint64(f.fsize))
	}
	if f.cssize < f.ncg*16 {
		return fmt.Errorf("inconsistent cylinder summary size %d", f.cssize)
	}
	f.cs = make([]byte, f.cssize)
	if _, err := f.file.ReadAt(f.cs, int64(f.csaddr)*int64(f.fsize)); err != nil {
		return fmt.Errorf("read cylinder group summaries: %w", err)
	}
	f.cgs = make([]*cgroup, f.ncg)
	return nil
}

// sbField reads a value that the superblock has in a 64-bit field or, in the
// older form, in a 32-bit one.
func (f *Image2) sbField(off64, off32 int) uint64 {
	if f.wide {
		return f.sbU64(off64)
	}
	return uint64(f.sbU32(off32))
}

func isPow2(n uint32) bool { return n != 0 && n&(n-1) == 0 }

// Close writes what is pending and closes the image.
func (f *Image2) Close() error {
	var err error
	if !f.readOnly {
		err = f.Flush()
	}
	if cerr := f.file.Close(); err == nil {
		err = cerr
	}
	return err
}

// Format returns Format2.
func (f *Image2) Format() Format { return Format2 }

// Path returns the image file path.
func (f *Image2) Path() string { return f.path }

// BlkSize returns the block size.
func (f *Image2) BlkSize() uint32 { return f.bsize }

// Geometry describes a format 2 image for the info command.
type Geometry struct {
	BlockSize, FragSize uint32
	Fragments           uint64 // size of the file system in fragments
	Groups              uint32
	InodesPerGroup      uint32
	FragsPerGroup       uint32
	DataFrags           uint64 // fragments usable for data
	FreeBlocks          uint64 // whole blocks free
	FreeFrags           uint64 // single free fragments
	FreeInodes          uint64
	Dirs                uint64
	MinFree             uint32 // percent
	Created             time.Time
	Label               string
}

// Geometry returns the layout and the free counts, as of the last write.
func (f *Image2) Geometry() Geometry {
	g := Geometry{
		BlockSize: f.bsize, FragSize: f.fsize, Fragments: f.size, Groups: f.ncg,
		InodesPerGroup: f.ipg, FragsPerGroup: f.fpg, DataFrags: f.sbField(sbDsize, sbOldDsize),
		MinFree: f.sbU32(sbMinfree), Created: time.Unix(int64(f.sbField(sbTime, sbOldTime)), 0),
		Label: cstring(f.sb[sbVolname : sbVolname+32]),
	}
	for c := uint32(0); c < f.ncg; c++ {
		e := f.cs[c*16:]
		g.Dirs += uint64(be.Uint32(e[0:]))
		g.FreeBlocks += uint64(be.Uint32(e[4:]))
		g.FreeInodes += uint64(be.Uint32(e[8:]))
		g.FreeFrags += uint64(be.Uint32(e[12:]))
	}
	return g
}

func cstring(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

// --- addresses ---

func (f *Image2) cgbase(c uint32) uint64 { return uint64(f.fpg) * uint64(c) }
func (f *Image2) cgstart(c uint32) uint64 {
	return f.cgbase(c) + uint64(f.cgoffset)*uint64(c&^f.cgmask)
}
func (f *Image2) cgsblock(c uint32) uint64 { return f.cgstart(c) + uint64(f.sblkno) }
func (f *Image2) cgtod(c uint32) uint64    { return f.cgstart(c) + uint64(f.cblkno) }
func (f *Image2) cgimin(c uint32) uint64   { return f.cgstart(c) + uint64(f.iblkno) }
func (f *Image2) cgdmin(c uint32) uint64   { return f.cgstart(c) + uint64(f.dblkno) }

// fragOff is the byte offset of a fragment.
func (f *Image2) fragOff(frag uint64) int64 { return int64(frag) * int64(f.fsize) }

func (f *Image2) readAt(b []byte, off int64) error {
	_, err := f.file.ReadAt(b, off)
	return err
}

func (f *Image2) writeAt(b []byte, off int64) error {
	if f.readOnly {
		return fmt.Errorf("image is read-only")
	}
	_, err := f.file.WriteAt(b, off)
	return err
}
