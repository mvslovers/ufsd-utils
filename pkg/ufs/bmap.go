package ufs

import "fmt"

// Format 1 maps the blocks of a file through addr[0..15] (direct), addr[16]
// (single indirect), addr[17] (double indirect) and addr[18] (triple
// indirect). An indirect block is a sector of big-endian block numbers;
// a number of 0 is a hole. These helpers are the only place that walks
// that tree. The recursion is at most three levels deep.

// ptrsPerBlock is the number of block numbers one indirect block holds.
func (img *Image) ptrsPerBlock() uint64 { return uint64(img.blkSize / 4) }

// maxFileBlocks is the number of blocks the address list can map.
func (img *Image) maxFileBlocks() uint64 {
	n := img.ptrsPerBlock()
	return NAddrDirect + n + n*n + n*n*n
}

// bmapPath returns where the logical block lbn lives: the index into addr
// and, for an indirect block, the index inside each indirect block on the
// way down (outermost first).
func (img *Image) bmapPath(lbn uint64) (slot int, idx []uint64, err error) {
	n := img.ptrsPerBlock()
	if lbn < NAddrDirect {
		return int(lbn), nil, nil
	}
	lbn -= NAddrDirect
	if lbn < n {
		return NAddrIndex1, []uint64{lbn}, nil
	}
	lbn -= n
	if lbn < n*n {
		return NAddrIndex2, []uint64{lbn / n, lbn % n}, nil
	}
	lbn -= n * n
	if lbn < n*n*n {
		return NAddrIndex3, []uint64{lbn / (n * n), lbn / n % n, lbn % n}, nil
	}
	return 0, nil, fmt.Errorf("file block beyond the address list")
}

// bmap returns the sector that holds logical block lbn of a file, or 0 if
// the block is a hole.
func (img *Image) bmap(di *DiskInode, lbn uint64) (uint32, error) {
	slot, idx, err := img.bmapPath(lbn)
	if err != nil {
		return 0, err
	}
	sector := di.Addr[slot]
	if sector == 0 || len(idx) == 0 {
		return sector, nil
	}
	buf := make([]byte, img.blkSize)
	for _, i := range idx {
		if sector >= img.sb.VolumeSize {
			return 0, fmt.Errorf("indirect block %d is outside the volume", sector)
		}
		if err := img.ReadSector(sector, buf); err != nil {
			return 0, fmt.Errorf("read indirect block %d: %w", sector, err)
		}
		sector = be.Uint32(buf[i*4:])
		if sector == 0 {
			return 0, nil
		}
	}
	return sector, nil
}

// bmapSet points logical block lbn of a file at sector, allocating the
// indirect blocks on the way. It changes di.Addr when it allocates in the
// address list; the caller writes the inode.
func (img *Image) bmapSet(di *DiskInode, lbn uint64, sector uint32) error {
	slot, idx, err := img.bmapPath(lbn)
	if err != nil {
		return err
	}
	if len(idx) == 0 {
		di.Addr[slot] = sector
		return nil
	}
	if di.Addr[slot] == 0 {
		b, err := img.AllocBlock()
		if err != nil {
			return fmt.Errorf("alloc indirect block: %w", err)
		}
		di.Addr[slot] = b
	}
	cur := di.Addr[slot]
	buf := make([]byte, img.blkSize)
	for n, i := range idx {
		if err := img.ReadSector(cur, buf); err != nil {
			return fmt.Errorf("read indirect block %d: %w", cur, err)
		}
		if n == len(idx)-1 {
			be.PutUint32(buf[i*4:], sector)
			return img.WriteSector(cur, buf)
		}
		next := be.Uint32(buf[i*4:])
		if next == 0 {
			next, err = img.AllocBlock()
			if err != nil {
				return fmt.Errorf("alloc indirect block: %w", err)
			}
			be.PutUint32(buf[i*4:], next)
			if err := img.WriteSector(cur, buf); err != nil {
				return err
			}
		}
		cur = next
	}
	return nil
}

// freeTree frees the indirect block sector (level 1 = it points at data
// blocks) and everything below it.
func (img *Image) freeTree(sector uint32, level int) error {
	if sector == 0 {
		return nil
	}
	if sector >= img.sb.VolumeSize {
		return fmt.Errorf("indirect block %d is outside the volume", sector)
	}
	buf := make([]byte, img.blkSize)
	if err := img.ReadSector(sector, buf); err != nil {
		return err
	}
	for i := uint32(0); i < img.blkSize/4; i++ {
		b := be.Uint32(buf[i*4:])
		if b == 0 {
			continue
		}
		if level > 1 {
			if err := img.freeTree(b, level-1); err != nil {
				return err
			}
		} else if err := img.FreeBlock(b); err != nil {
			return err
		}
	}
	return img.FreeBlock(sector)
}

// readData returns the first size bytes of an inode's data. Holes read as
// zero.
func (img *Image) readData(di *DiskInode, size uint64) ([]byte, error) {
	data := make([]byte, size)
	buf := make([]byte, img.blkSize)
	bs := uint64(img.blkSize)
	for off := uint64(0); off < size; off += bs {
		sector, err := img.bmap(di, off/bs)
		if err != nil {
			return nil, err
		}
		if sector == 0 {
			continue
		}
		if err := img.ReadSector(sector, buf); err != nil {
			return nil, fmt.Errorf("read block %d (sector %d): %w", off/bs, sector, err)
		}
		copy(data[off:], buf)
	}
	return data, nil
}

// pointerBlocks is the number of indirect blocks a file of n blocks needs.
func (img *Image) pointerBlocks(n uint64) uint64 {
	p := img.ptrsPerBlock()
	if n <= NAddrDirect {
		return 0
	}
	n -= NAddrDirect
	total := uint64(1) // single
	if n <= p {
		return total
	}
	n -= p
	total += 1 + (min(n, p*p)+p-1)/p // double: its block and the second level
	if n <= p*p {
		return total
	}
	n -= p * p
	total += 1 + (n+p*p-1)/(p*p) + (n+p-1)/p // triple: three levels
	return total
}
