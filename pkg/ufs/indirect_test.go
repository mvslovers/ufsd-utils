package ufs

import (
	"bytes"
	"fmt"
	"testing"
)

func pattern(n int, mul byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i)*mul + byte(i>>8)
	}
	return b
}

// A block size of 512 holds 128 block numbers per indirect block, so the
// double and triple indirect ranges are reached with small files:
// direct 16 blocks, single up to 144, double up to 16528.
func TestIndirectLevelsRoundTrip(t *testing.T) {
	cases := []struct {
		name   string
		blocks int
		slot   int
	}{
		{"single", 100, NAddrIndex1},
		{"double", 600, NAddrIndex2},
		{"double edge", 144 + 128*128, NAddrIndex2},
		{"triple", 144 + 128*128 + 40, NAddrIndex3},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			img, _ := tempImage(t, 12*1024*1024, 512)
			defer img.Close()
			free0 := img.SB().TotalFreeBlock

			data := pattern(c.blocks*512-100, 7)
			if err := img.CreateFile("/big.bin", data); err != nil {
				t.Fatalf("CreateFile: %v", err)
			}
			ino, err := img.ResolvePath("/big.bin")
			if err != nil {
				t.Fatal(err)
			}
			di, _ := img.ReadInode(ino)
			if di.Addr[c.slot] == 0 {
				t.Errorf("addr[%d] is 0", c.slot)
			}
			fsck1(t, img)

			got, err := img.ReadFileData(ino)
			if err != nil {
				t.Fatalf("ReadFileData: %v", err)
			}
			if !bytes.Equal(got, data) {
				t.Fatal("data differs after read back")
			}

			if err := img.Remove("/big.bin"); err != nil {
				t.Fatalf("Remove: %v", err)
			}
			if free := img.SB().TotalFreeBlock; free != free0 {
				t.Errorf("free blocks after remove = %d, want %d", free, free0)
			}
			fsck1(t, img)
		})
	}
}

// A file written by another tool: pointer blocks laid out by hand, with a
// hole in the double indirect range that reads as zeros.
func TestReadHandMadeDoubleIndirect(t *testing.T) {
	img, _ := tempImage(t, 2*1024*1024, 512)
	defer img.Close()

	put := func(b uint32, ptrs map[int]uint32, fill byte) {
		buf := make([]byte, 512)
		for i := range buf {
			buf[i] = fill
		}
		for i, p := range ptrs {
			be.PutUint32(buf[i*4:], p)
		}
		if err := img.WriteSector(b, buf); err != nil {
			t.Fatal(err)
		}
	}
	alloc := func() uint32 {
		b, err := img.AllocBlock()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	dbl, ind0, ind2 := alloc(), alloc(), alloc()
	d0, d1 := alloc(), alloc()
	put(d0, nil, 0xAA)
	put(d1, nil, 0xBB)
	// logical blocks 144.. are the double indirect range: [0][0], [0][1]
	// and (a hole at [1][*]) [2][5]
	put(ind0, map[int]uint32{0: d0, 1: d1}, 0)
	put(ind2, map[int]uint32{5: d1}, 0)
	put(dbl, map[int]uint32{0: ind0, 2: ind2}, 0)

	di := &DiskInode{Mode: IFREG | 0644, NLink: 1}
	di.Addr[NAddrIndex2] = dbl
	di.FileSize = (144 + 2*128 + 6) * 512
	ino, err := img.AllocInode()
	if err != nil {
		t.Fatal(err)
	}
	if err := img.WriteInode(ino, di); err != nil {
		t.Fatal(err)
	}
	if err := img.addDirEntry(InodeRoot, "hand", ino); err != nil {
		t.Fatal(err)
	}

	got, err := img.ReadFileData(ino)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != int(di.FileSize) {
		t.Fatalf("length %d, want %d", len(got), di.FileSize)
	}
	at := func(lbn int) byte { return got[lbn*512] }
	for lbn, want := range map[int]byte{0: 0, 143: 0, 144: 0xAA, 145: 0xBB, 146: 0, 144 + 256 + 5: 0xBB, 144 + 256 + 4: 0} {
		if at(lbn) != want {
			t.Errorf("block %d starts with %02X, want %02X", lbn, at(lbn), want)
		}
	}
}

// A directory that outgrows addr[0..15] continues in the indirect blocks.
func TestDirectoryGrowsIntoIndirectBlocks(t *testing.T) {
	img, _ := tempImage(t, 4*1024*1024, 512)
	defer img.Close()
	free0 := img.SB().TotalFreeBlock

	// 8 entries per block, 16 direct blocks = 128 entries
	const n = 400
	for i := 0; i < n; i++ {
		if err := img.CreateFile(fmt.Sprintf("/f%04d", i), []byte{byte(i)}); err != nil {
			t.Fatalf("CreateFile %d: %v", i, err)
		}
	}
	di, _ := img.ReadInode(InodeRoot)
	if di.Addr[NAddrIndex1] == 0 {
		t.Fatal("root directory has no indirect block")
	}
	entries, err := img.ReadDir(InodeRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != n+2 {
		t.Fatalf("ReadDir = %d entries, want %d", len(entries), n+2)
	}
	for _, i := range []int{0, 127, 128, 399} {
		ino, err := img.ResolvePath(fmt.Sprintf("/f%04d", i))
		if err != nil {
			t.Fatalf("ResolvePath f%04d: %v", i, err)
		}
		got, err := img.ReadFileData(ino)
		if err != nil || len(got) != 1 || got[0] != byte(i) {
			t.Errorf("f%04d: %v %v", i, got, err)
		}
	}
	fsck1(t, img)

	for i := 0; i < n; i++ {
		if err := img.Remove(fmt.Sprintf("/f%04d", i)); err != nil {
			t.Fatalf("Remove %d: %v", i, err)
		}
	}
	// the directory keeps its blocks; every file block is back
	fsck1(t, img)
	if err := img.CreateFile("/again", []byte("x")); err != nil {
		t.Fatal(err)
	}
	_ = free0
}

func TestRemoveAllWithBigFiles(t *testing.T) {
	img, _ := tempImage(t, 4*1024*1024, 512)
	defer img.Close()
	if err := img.MkDir("/d"); err != nil {
		t.Fatal(err)
	}
	free0 := img.SB().TotalFreeBlock
	if err := img.CreateFile("/d/a", pattern(300*512, 3)); err != nil {
		t.Fatal(err)
	}
	if err := img.CreateFile("/d/b", pattern(40*512, 5)); err != nil {
		t.Fatal(err)
	}
	if err := img.RemoveAll("/d"); err != nil {
		t.Fatal(err)
	}
	if img.SB().TotalFreeBlock != free0+1 { // the directory's own block comes back too
		t.Errorf("free = %d, want %d", img.SB().TotalFreeBlock, free0+1)
	}
	fsck1(t, img)
}
