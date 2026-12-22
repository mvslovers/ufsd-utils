package ufs

import "fmt"

// Block mapping. A block pointer in an inode is a fragment address. The
// last block of a file of up to 12 blocks may be a run of fragments; every
// other block is a whole block. The indirect blocks are whole blocks.

// maxLbn is the number of blocks a file can have.
func (f *Image2) maxLbn() uint64 {
	n := uint64(f.nindir)
	return ffsNDAddr + n + n*n + n*n*n
}

// lblkSize is the number of bytes allocated to logical block lbn of a file
// of the given size.
func (f *Image2) lblkSize(size, lbn uint64) uint32 {
	bs := uint64(f.bsize)
	if lbn >= ffsNDAddr || size >= (lbn+1)*bs {
		return f.bsize
	}
	rest := size - lbn*bs
	fs := uint64(f.fsize)
	return uint32((rest + fs - 1) / fs * fs)
}

// lbnPath says where logical block lbn is pointed at: the slot in the
// inode (0 to 11 direct, 12 to 14 indirect) and the index in each indirect
// block on the way down.
func (f *Image2) lbnPath(lbn uint64) (slot int, idx []uint64, err error) {
	n := uint64(f.nindir)
	if lbn < ffsNDAddr {
		return int(lbn), nil, nil
	}
	l := lbn - ffsNDAddr
	if l < n {
		return ffsNDAddr, []uint64{l}, nil
	}
	l -= n
	if l < n*n {
		return ffsNDAddr + 1, []uint64{l / n, l % n}, nil
	}
	l -= n * n
	if l < n*n*n {
		return ffsNDAddr + 2, []uint64{l / (n * n), l / n % n, l % n}, nil
	}
	return 0, nil, fmt.Errorf("file block %d is beyond the largest file", lbn)
}

func ptrSlot(d *dinode2, slot int) *uint32 {
	if slot < ffsNDAddr {
		return &d.DB[slot]
	}
	return &d.IB[slot-ffsNDAddr]
}

// bmap returns the fragment address of logical block lbn, 0 for a hole.
func (f *Image2) bmap(d *dinode2, lbn uint64) (uint32, error) {
	slot, idx, err := f.lbnPath(lbn)
	if err != nil {
		return 0, err
	}
	cur := *ptrSlot(d, slot)
	if cur == 0 || len(idx) == 0 {
		return cur, nil
	}
	buf := make([]byte, f.bsize)
	for _, i := range idx {
		if uint64(cur) >= f.size {
			return 0, fmt.Errorf("indirect block %d is outside the file system", cur)
		}
		if err := f.readAt(buf, f.fragOff(uint64(cur))); err != nil {
			return 0, fmt.Errorf("read indirect block %d: %w", cur, err)
		}
		cur = be.Uint32(buf[i*4:])
		if cur == 0 {
			return 0, nil
		}
	}
	return cur, nil
}

// secs is the number of 512-byte units in n bytes.
func secs(n uint32) uint32 { return n / 512 }

// setBlock points logical block lbn at frag, allocating the indirect blocks
// it needs and counting them in d.Blocks. group is the group to allocate
// them in.
func (f *Image2) setBlock(d *dinode2, lbn uint64, frag, group uint32) error {
	slot, idx, err := f.lbnPath(lbn)
	if err != nil {
		return err
	}
	if len(idx) == 0 {
		d.DB[slot] = frag
		return nil
	}
	zero := make([]byte, f.bsize)
	newInd := func(pref uint32) (uint32, error) {
		b, err := f.allocBlock(group, pref)
		if err != nil {
			return 0, err
		}
		d.Blocks += secs(f.bsize)
		return b, f.writeAt(zero, f.fragOff(uint64(b)))
	}
	p := ptrSlot(d, slot)
	if *p == 0 {
		if *p, err = newInd(0); err != nil {
			return err
		}
	}
	cur := *p
	buf := make([]byte, f.bsize)
	for n, i := range idx {
		if err := f.readAt(buf, f.fragOff(uint64(cur))); err != nil {
			return err
		}
		if n == len(idx)-1 {
			be.PutUint32(buf[i*4:], frag)
			return f.writeAt(buf, f.fragOff(uint64(cur)))
		}
		next := be.Uint32(buf[i*4:])
		if next == 0 {
			if next, err = newInd(cur + f.frag); err != nil {
				return err
			}
			be.PutUint32(buf[i*4:], next)
			if err := f.writeAt(buf, f.fragOff(uint64(cur))); err != nil {
				return err
			}
		}
		cur = next
	}
	return nil
}

// grow makes the allocation of an inode fit newSize bytes, which must not
// be less than d.Size. It does not change d.Size. With zero set, newly
// allocated blocks are cleared.
func (f *Image2) grow(ino uint32, d *dinode2, newSize uint64, zero bool) error {
	if newSize == 0 {
		return nil
	}
	bs := uint64(f.bsize)
	newLast := (newSize - 1) / bs
	if newLast >= f.maxLbn() {
		return fmt.Errorf("file too large")
	}
	oldSize := d.Size
	first := uint64(0)
	if oldSize > 0 {
		first = (oldSize - 1) / bs
	}
	group := ino / f.ipg
	var prev uint32
	for lbn := first; lbn <= newLast; lbn++ {
		want := f.lblkSize(newSize, lbn)
		cur, err := f.bmap(d, lbn)
		if err != nil {
			return err
		}
		have := uint32(0)
		if cur != 0 {
			have = f.lblkSize(oldSize, lbn)
		}
		if cur != 0 && have >= want {
			prev = cur
			continue
		}
		var frag uint32
		switch {
		case cur != 0:
			// a run of fragments that has to get longer (lbn < 12)
			if f.tryExtend(cur, have/f.fsize, want/f.fsize) {
				frag = cur
				d.Blocks += secs(want - have)
				break
			}
			frag, err = f.allocRun(group, want)
			if err != nil {
				return err
			}
			if err := f.copyRun(cur, frag, have); err != nil {
				return err
			}
			if err := f.freeFrags(cur, have/f.fsize); err != nil {
				return err
			}
			d.Blocks += secs(want - have)
		default:
			pref := uint32(0)
			if prev != 0 && want == f.bsize {
				pref = prev + f.frag
			}
			if want == f.bsize {
				frag, err = f.allocBlock(group, pref)
			} else {
				frag, err = f.allocFrags(group, want/f.fsize)
			}
			if err != nil {
				return err
			}
			d.Blocks += secs(want)
			if zero {
				if err := f.writeAt(make([]byte, want), f.fragOff(uint64(frag))); err != nil {
					return err
				}
			}
		}
		if err := f.setBlock(d, lbn, frag, group); err != nil {
			return err
		}
		prev = frag
	}
	return nil
}

func (f *Image2) allocRun(group, bytes uint32) (uint32, error) {
	if bytes == f.bsize {
		return f.allocBlock(group, 0)
	}
	return f.allocFrags(group, bytes/f.fsize)
}

// copyRun copies n bytes from one run of fragments to another and clears
// the rest of the new run.
func (f *Image2) copyRun(from, to, n uint32) error {
	buf := make([]byte, n)
	if err := f.readAt(buf, f.fragOff(uint64(from))); err != nil {
		return err
	}
	return f.writeAt(buf, f.fragOff(uint64(to)))
}

// maxInMemory is the most one read returns: the whole file is held in
// memory, and a size of exabytes is a damaged inode.
const maxInMemory = 1 << 32

// readData returns n bytes of a file from offset off. Holes read as zero.
func (f *Image2) readData(d *dinode2, off, n uint64) ([]byte, error) {
	if off >= d.Size {
		return nil, nil
	}
	if off+n > d.Size {
		n = d.Size - off
	}
	if n > maxInMemory {
		return nil, fmt.Errorf("%d bytes do not fit in memory in one piece", n)
	}
	out := make([]byte, n)
	bs := uint64(f.bsize)
	for done := uint64(0); done < n; {
		lbn := (off + done) / bs
		inBlk := (off + done) % bs
		chunk := bs - inBlk
		if chunk > n-done {
			chunk = n - done
		}
		frag, err := f.bmap(d, lbn)
		if err != nil {
			return nil, err
		}
		if frag != 0 {
			if uint64(frag) >= f.size {
				return nil, fmt.Errorf("block %d is outside the file system", frag)
			}
			if err := f.readAt(out[done:done+chunk], f.fragOff(uint64(frag))+int64(inBlk)); err != nil {
				return nil, fmt.Errorf("read block %d: %w", frag, err)
			}
		}
		done += chunk
	}
	return out, nil
}

// writeData writes data at off into blocks that are already allocated.
func (f *Image2) writeData(d *dinode2, off uint64, data []byte) error {
	bs := uint64(f.bsize)
	for done := uint64(0); done < uint64(len(data)); {
		lbn := (off + done) / bs
		inBlk := (off + done) % bs
		chunk := bs - inBlk
		if chunk > uint64(len(data))-done {
			chunk = uint64(len(data)) - done
		}
		frag, err := f.bmap(d, lbn)
		if err != nil {
			return err
		}
		if frag == 0 {
			return fmt.Errorf("write to unallocated block %d", lbn)
		}
		if err := f.writeAt(data[done:done+chunk], f.fragOff(uint64(frag))+int64(inBlk)); err != nil {
			return err
		}
		done += chunk
	}
	return nil
}

// writeWhole writes the whole content of a file from offset 0. The last
// block is padded with zeros to the end of what is allocated for it, so no
// old bytes stay in the slack.
func (f *Image2) writeWhole(d *dinode2, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	last := uint64(len(data)-1) / uint64(f.bsize)
	end := last*uint64(f.bsize) + uint64(f.lblkSize(uint64(len(data)), last))
	if end > uint64(len(data)) {
		padded := make([]byte, end)
		copy(padded, data)
		data = padded
	}
	return f.writeData(d, 0, data)
}

// freeData gives back every block of an inode: the data blocks, the runs
// of fragments, the indirect blocks.
func (f *Image2) freeData(d *dinode2) error {
	bs := uint64(f.bsize)
	nblk := (d.Size + bs - 1) / bs
	for lbn := uint64(0); lbn < ffsNDAddr; lbn++ {
		if d.DB[lbn] == 0 {
			continue
		}
		n := f.frag
		if lbn < nblk {
			n = f.lblkSize(d.Size, lbn) / f.fsize
		}
		if err := f.freeFrags(d.DB[lbn], n); err != nil {
			return err
		}
		d.DB[lbn] = 0
	}
	for level := 1; level <= 3; level++ {
		if err := f.freeTree(d.IB[level-1], level); err != nil {
			return err
		}
		d.IB[level-1] = 0
	}
	d.Blocks = 0
	return nil
}

func (f *Image2) freeTree(frag uint32, level int) error {
	if frag == 0 {
		return nil
	}
	if uint64(frag) >= f.size {
		return fmt.Errorf("indirect block %d is outside the file system", frag)
	}
	buf := make([]byte, f.bsize)
	if err := f.readAt(buf, f.fragOff(uint64(frag))); err != nil {
		return err
	}
	for i := uint32(0); i < f.nindir; i++ {
		b := be.Uint32(buf[i*4:])
		if b == 0 {
			continue
		}
		if level > 1 {
			if err := f.freeTree(b, level-1); err != nil {
				return err
			}
		} else if err := f.freeFrags(b, f.frag); err != nil {
			return err
		}
	}
	return f.freeFrags(frag, f.frag)
}
