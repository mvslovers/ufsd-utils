package ufs

import (
	"fmt"
	"testing"
)

// fsck1 checks a format 1 image the way a scan of the volume would: every
// block is in exactly one place (an inode, the free chain, or metadata) and
// the counters in the superblock agree. It fails the test on the first
// inconsistency.
func fsck1(t *testing.T, img *Image) {
	t.Helper()
	sb := img.SB()
	nblk := sb.VolumeSize
	owner := make([]string, nblk)
	claim := func(b uint32, who string) {
		t.Helper()
		if b < sb.DataBlockStart || b >= nblk {
			t.Fatalf("%s: block %d is outside the data area", who, b)
		}
		if owner[b] != "" {
			t.Fatalf("block %d is in use twice: %s and %s", b, owner[b], who)
		}
		owner[b] = who
	}

	// Blocks of every live inode.
	var tree func(sector uint32, level int, who string)
	tree = func(sector uint32, level int, who string) {
		if sector == 0 {
			return
		}
		claim(sector, who)
		buf := make([]byte, img.blkSize)
		if err := img.ReadSector(sector, buf); err != nil {
			t.Fatal(err)
		}
		for i := uint32(0); i < img.blkSize/4; i++ {
			b := be.Uint32(buf[i*4:])
			if b == 0 {
				continue
			}
			if level > 1 {
				tree(b, level-1, who)
			} else {
				claim(b, who)
			}
		}
	}
	totalInodes := (sb.DataBlockStart - IListSector) * sb.InodesPerBlock
	usedInodes := uint32(0)
	for ino := uint32(InodeRoot); ino <= totalInodes; ino++ {
		di, err := img.ReadInode(ino)
		if err != nil {
			t.Fatal(err)
		}
		if di.Mode == 0 {
			continue
		}
		usedInodes++
		who := fmt.Sprintf("inode %d", ino)
		for i := 0; i < NAddrDirect; i++ {
			if di.Addr[i] != 0 {
				claim(di.Addr[i], who)
			}
		}
		for level := 1; level <= 3; level++ {
			tree(di.Addr[NAddrDirect+level-1], level, who)
		}
	}
	if free := totalInodes - 1 - usedInodes; free != sb.TotalFreeInode {
		t.Errorf("free inodes: %d counted, superblock says %d", free, sb.TotalFreeInode)
	}

	// The free chain.
	list := append([]uint32(nil), sb.FreeBlock[:sb.NFreeBlock]...)
	nfree := uint32(0)
	for len(list) > 0 {
		for _, b := range list {
			claim(b, "free list")
			nfree++
		}
		if nfree >= sb.TotalFreeBlock || list[0] == 0 {
			break
		}
		buf := make([]byte, img.blkSize)
		if err := img.ReadSector(list[0], buf); err != nil {
			t.Fatal(err)
		}
		n := be.Uint32(buf)
		if n == 0 || n > MaxFreeBlock {
			break
		}
		list = list[:0]
		for i := uint32(0); i < n; i++ {
			list = append(list, be.Uint32(buf[4+i*4:]))
		}
	}
	if nfree != sb.TotalFreeBlock {
		t.Errorf("free blocks: %d on the chain, superblock says %d", nfree, sb.TotalFreeBlock)
	}
	if rest := nblk - sb.DataBlockStart - nfree; rest > 0 {
		used := uint32(0)
		for b := sb.DataBlockStart; b < nblk; b++ {
			if owner[b] != "" && owner[b] != "free list" {
				used++
			}
		}
		if used != rest {
			t.Errorf("%d blocks are in no inode and not free", rest-used)
		}
	}
}
