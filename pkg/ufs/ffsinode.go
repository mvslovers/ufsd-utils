package ufs

import (
	"fmt"
	"time"
)

const ffsInodeLen = 128

// dinode2 is a UFS1 inode (struct ufs1_dinode).
type dinode2 struct {
	Mode      uint16
	NLink     uint16
	Size      uint64
	ATime     int32
	ATimeNsec uint32
	MTime     int32
	MTimeNsec uint32
	CTime     int32
	CTimeNsec uint32
	DB        [ffsNDAddr]uint32
	IB        [ffsNIAddr]uint32
	Flags     uint32
	Blocks    uint32 // 512-byte units, indirect blocks included
	Gen       uint32
	UID, GID  uint32
	CodePage  uint32 // bytes 120 to 123, 0 = system default
	Spare     uint32
}

func (d *dinode2) encode(b []byte) {
	be.PutUint16(b[0:], d.Mode)
	be.PutUint16(b[2:], d.NLink)
	be.PutUint64(b[8:], d.Size)
	be.PutUint32(b[16:], uint32(d.ATime))
	be.PutUint32(b[20:], d.ATimeNsec)
	be.PutUint32(b[24:], uint32(d.MTime))
	be.PutUint32(b[28:], d.MTimeNsec)
	be.PutUint32(b[32:], uint32(d.CTime))
	be.PutUint32(b[36:], d.CTimeNsec)
	for i, v := range d.DB {
		be.PutUint32(b[40+4*i:], v)
	}
	for i, v := range d.IB {
		be.PutUint32(b[88+4*i:], v)
	}
	be.PutUint32(b[100:], d.Flags)
	be.PutUint32(b[104:], d.Blocks)
	be.PutUint32(b[108:], d.Gen)
	be.PutUint32(b[112:], d.UID)
	be.PutUint32(b[116:], d.GID)
	be.PutUint32(b[120:], d.CodePage)
	be.PutUint32(b[124:], d.Spare)
}

func (d *dinode2) decode(b []byte) {
	d.Mode = be.Uint16(b[0:])
	d.NLink = be.Uint16(b[2:])
	d.Size = be.Uint64(b[8:])
	d.ATime = int32(be.Uint32(b[16:]))
	d.ATimeNsec = be.Uint32(b[20:])
	d.MTime = int32(be.Uint32(b[24:]))
	d.MTimeNsec = be.Uint32(b[28:])
	d.CTime = int32(be.Uint32(b[32:]))
	d.CTimeNsec = be.Uint32(b[36:])
	for i := range d.DB {
		d.DB[i] = be.Uint32(b[40+4*i:])
	}
	for i := range d.IB {
		d.IB[i] = be.Uint32(b[88+4*i:])
	}
	d.Flags = be.Uint32(b[100:])
	d.Blocks = be.Uint32(b[104:])
	d.Gen = be.Uint32(b[108:])
	d.UID = be.Uint32(b[112:])
	d.GID = be.Uint32(b[116:])
	d.CodePage = be.Uint32(b[120:])
	d.Spare = be.Uint32(b[124:])
}

// fastLink returns the bytes of a symbolic link stored in the inode.
func (d *dinode2) fastLink() []byte {
	var raw [ffsMaxSymlink]byte
	for i, v := range d.DB {
		be.PutUint32(raw[4*i:], v)
	}
	for i, v := range d.IB {
		be.PutUint32(raw[48+4*i:], v)
	}
	return raw[:d.Size]
}

// setFastLink stores a short symbolic link in the block pointers.
func (d *dinode2) setFastLink(target []byte) {
	var raw [ffsMaxSymlink]byte
	copy(raw[:], target)
	for i := range d.DB {
		d.DB[i] = be.Uint32(raw[4*i:])
	}
	for i := range d.IB {
		d.IB[i] = be.Uint32(raw[48+4*i:])
	}
	d.Size = uint64(len(target))
}

// isFastLink says whether the inode is a symbolic link kept in the inode.
func (f *Image2) isFastLink(d *dinode2) bool {
	return d.Mode&IFMT == IFLNK && d.Size < uint64(f.sbU32(sbMaxsymlink))
}

func (f *Image2) inodeOff(ino uint32) (int64, error) {
	if ino < 1 || uint64(ino) >= uint64(f.ncg)*uint64(f.ipg) {
		return 0, fmt.Errorf("inode %d is outside the file system", ino)
	}
	x, n := ino/f.ipg, ino%f.ipg
	return f.fragOff(f.cgimin(x)) + int64(n)*ffsInodeLen, nil
}

func (f *Image2) readInode(ino uint32) (*dinode2, error) {
	off, err := f.inodeOff(ino)
	if err != nil {
		return nil, err
	}
	var buf [ffsInodeLen]byte
	if err := f.readAt(buf[:], off); err != nil {
		return nil, fmt.Errorf("read inode %d: %w", ino, err)
	}
	d := &dinode2{}
	d.decode(buf[:])
	return d, nil
}

func (f *Image2) writeInode(ino uint32, d *dinode2) error {
	off, err := f.inodeOff(ino)
	if err != nil {
		return err
	}
	var buf [ffsInodeLen]byte
	d.encode(buf[:])
	return f.writeAt(buf[:], off)
}

// setTimes sets all three times of an inode to t.
func (d *dinode2) setTimes(t time.Time) {
	s, ns := unixParts(t)
	d.ATime, d.ATimeNsec = s, ns
	d.MTime, d.MTimeNsec = s, ns
	d.CTime, d.CTimeNsec = s, ns
}

func unixParts(t time.Time) (int32, uint32) {
	return clampTime(t.Unix()), uint32(t.Nanosecond())
}

// clampTime fits seconds into the signed 32 bits an UFS1 inode has.
func clampTime(s int64) int32 {
	switch {
	case s > 1<<31-1:
		return 1<<31 - 1
	case s < -(1 << 31):
		return -(1 << 31)
	}
	return int32(s)
}

// Stat returns the attributes of an inode.
func (f *Image2) Stat(ino uint32) (*Stat, error) {
	d, err := f.readInode(ino)
	if err != nil {
		return nil, err
	}
	return &Stat{
		Ino: ino, Mode: d.Mode, NLink: uint32(d.NLink), Size: d.Size,
		UID: d.UID, GID: d.GID,
		Owner: fmt.Sprint(d.UID), Group: fmt.Sprint(d.GID),
		ATime:    time.Unix(int64(d.ATime), int64(d.ATimeNsec)),
		MTime:    time.Unix(int64(d.MTime), int64(d.MTimeNsec)),
		CTime:    time.Unix(int64(d.CTime), int64(d.CTimeNsec)),
		CodePage: d.CodePage,
	}, nil
}
