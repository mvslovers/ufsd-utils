package ufs

import (
	"bytes"
	"fmt"
)

// A UFS1 directory is a sequence of chunks of 512 bytes. A chunk holds
// entries { u32 d_ino; u16 d_reclen; u8 d_type; u8 d_namlen; name, NUL,
// padded to 4 }, and the reclens of a chunk add up to 512. An entry whose
// d_ino is 0 is free. Removing an entry adds its space to the entry before
// it, or clears d_ino if it is the first of its chunk.

// dirsiz is the space an entry with a name of n bytes needs.
func dirsiz(n int) int { return 8 + (n+1+3)&^3 }

type dirent struct {
	off    int // in the directory
	ino    uint32
	reclen int
	typ    uint8
	name   []byte
}

// parseChunk returns the entries of the chunk at base in data.
func parseChunk(data []byte, base int) ([]dirent, error) {
	var out []dirent
	for off := base; off < base+ffsDirBlk; {
		if off+8 > len(data) {
			return nil, fmt.Errorf("directory entry at %d runs off the directory", off)
		}
		reclen := int(be.Uint16(data[off+4:]))
		namlen := int(data[off+7])
		if reclen < 8 || reclen%4 != 0 || off+reclen > base+ffsDirBlk || 8+namlen > reclen {
			return nil, fmt.Errorf("directory entry at %d is damaged (reclen %d, namlen %d)", off, reclen, namlen)
		}
		out = append(out, dirent{
			off: off, ino: be.Uint32(data[off:]), reclen: reclen, typ: data[off+6],
			name: data[off+8 : off+8+namlen],
		})
		off += reclen
	}
	return out, nil
}

// readDirData returns the content of a directory.
func (f *Image2) readDirData(d *dinode2) ([]byte, error) {
	if d.Mode&IFMT != IFDIR {
		return nil, fmt.Errorf("not a directory")
	}
	if d.Size%ffsDirBlk != 0 {
		return nil, fmt.Errorf("directory size %d is not a multiple of %d", d.Size, ffsDirBlk)
	}
	return f.readData(d, 0, d.Size)
}

// List returns the entries of a directory.
func (f *Image2) List(dirIno uint32) ([]Entry, error) {
	d, err := f.readInode(dirIno)
	if err != nil {
		return nil, err
	}
	data, err := f.readDirData(d)
	if err != nil {
		return nil, fmt.Errorf("inode %d: %w", dirIno, err)
	}
	var out []Entry
	for base := 0; base < len(data); base += ffsDirBlk {
		ents, err := parseChunk(data, base)
		if err != nil {
			return nil, fmt.Errorf("inode %d: %w", dirIno, err)
		}
		for _, e := range ents {
			if e.ino != 0 {
				out = append(out, Entry{Ino: e.ino, Name: decodeName(e.name), Raw: append([]byte(nil), e.name...)})
			}
		}
	}
	return out, nil
}

// sameName compares a stored name with a wanted one; "." and ".." match in
// EBCDIC and, for images of earlier builds, in ASCII.
func sameName(stored, want []byte) bool {
	if bytes.Equal(stored, want) {
		return true
	}
	if w := decodeName(want); w == "." || w == ".." {
		return decodeName(stored) == w
	}
	return false
}

// lookup finds a name in a directory.
func (f *Image2) lookup(dirIno uint32, name []byte) (uint32, error) {
	d, err := f.readInode(dirIno)
	if err != nil {
		return 0, err
	}
	data, err := f.readDirData(d)
	if err != nil {
		return 0, fmt.Errorf("inode %d: %w", dirIno, err)
	}
	for base := 0; base < len(data); base += ffsDirBlk {
		ents, err := parseChunk(data, base)
		if err != nil {
			return 0, fmt.Errorf("inode %d: %w", dirIno, err)
		}
		for _, e := range ents {
			if e.ino != 0 && sameName(e.name, name) {
				return e.ino, nil
			}
		}
	}
	return 0, fmt.Errorf("%q not found", decodeName(name))
}

func putDirent(b []byte, ino uint32, reclen int, typ uint8, name []byte) {
	be.PutUint32(b[0:], ino)
	be.PutUint16(b[4:], uint16(reclen))
	b[6] = typ
	b[7] = uint8(len(name))
	n := copy(b[8:], name)
	for i := 8 + n; i < reclen && i < 8+n+4; i++ {
		b[i] = 0
	}
}

func dirType(mode uint16) uint8 {
	switch mode & IFMT {
	case IFDIR:
		return dtDir
	case IFREG:
		return dtReg
	case IFLNK:
		return dtLnk
	}
	return dtUnknown
}

// addEntry puts name into the directory dirIno, growing it by a chunk if
// no chunk has room. d is the directory's inode; it is written back.
func (f *Image2) addEntry(dirIno uint32, d *dinode2, name []byte, ino uint32, typ uint8) error {
	if len(name) == 0 || len(name) > ffsMaxName {
		return fmt.Errorf("name of %d bytes (1 to %d allowed)", len(name), ffsMaxName)
	}
	need := dirsiz(len(name))
	data, err := f.readDirData(d)
	if err != nil {
		return fmt.Errorf("inode %d: %w", dirIno, err)
	}
	for base := 0; base < len(data); base += ffsDirBlk {
		ents, err := parseChunk(data, base)
		if err != nil {
			return fmt.Errorf("inode %d: %w", dirIno, err)
		}
		chunk := data[base : base+ffsDirBlk]
		for _, e := range ents {
			rel := e.off - base
			if e.ino == 0 && e.reclen >= need {
				putDirent(chunk[rel:], ino, e.reclen, typ, name)
				return f.dirWrite(dirIno, d, base, chunk)
			}
			if used := dirsiz(len(e.name)); e.ino != 0 && e.reclen-used >= need {
				be.PutUint16(chunk[rel+4:], uint16(used))
				putDirent(chunk[rel+used:], ino, e.reclen-used, typ, name)
				return f.dirWrite(dirIno, d, base, chunk)
			}
		}
	}
	// no room: a new chunk
	newSize := d.Size + ffsDirBlk
	if err := f.grow(dirIno, d, newSize, true); err != nil {
		return err
	}
	chunk := make([]byte, ffsDirBlk)
	putDirent(chunk, ino, ffsDirBlk, typ, name)
	if err := f.writeData(d, d.Size, chunk); err != nil {
		return err
	}
	d.Size = newSize
	s, ns := unixParts(f.now())
	d.MTime, d.MTimeNsec, d.CTime, d.CTimeNsec = s, ns, s, ns
	return f.writeInode(dirIno, d)
}

// dirWrite writes one changed chunk back and notes the change in the inode.
func (f *Image2) dirWrite(dirIno uint32, d *dinode2, base int, chunk []byte) error {
	if err := f.writeData(d, uint64(base), chunk); err != nil {
		return err
	}
	s, ns := unixParts(f.now())
	d.MTime, d.MTimeNsec, d.CTime, d.CTimeNsec = s, ns, s, ns
	return f.writeInode(dirIno, d)
}

// removeEntry takes name out of a directory and returns the inode it named.
func (f *Image2) removeEntry(dirIno uint32, name []byte) (uint32, error) {
	d, err := f.readInode(dirIno)
	if err != nil {
		return 0, err
	}
	data, err := f.readDirData(d)
	if err != nil {
		return 0, fmt.Errorf("inode %d: %w", dirIno, err)
	}
	for base := 0; base < len(data); base += ffsDirBlk {
		ents, err := parseChunk(data, base)
		if err != nil {
			return 0, fmt.Errorf("inode %d: %w", dirIno, err)
		}
		for i, e := range ents {
			if e.ino == 0 || !sameName(e.name, name) {
				continue
			}
			chunk := data[base : base+ffsDirBlk]
			if i == 0 {
				be.PutUint32(chunk[e.off-base:], 0)
			} else {
				prev := ents[i-1]
				be.PutUint16(chunk[prev.off-base+4:], uint16(prev.reclen+e.reclen))
			}
			return e.ino, f.dirWrite(dirIno, d, base, chunk)
		}
	}
	return 0, fmt.Errorf("entry %q not found", decodeName(name))
}

// setDotDot points the ".." entry of a directory at parent.
func (f *Image2) setDotDot(dirIno, parent uint32) error {
	d, err := f.readInode(dirIno)
	if err != nil {
		return err
	}
	data, err := f.readDirData(d)
	if err != nil {
		return err
	}
	ents, err := parseChunk(data, 0)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if e.ino != 0 && decodeName(e.name) == ".." {
			be.PutUint32(data[e.off:], parent)
			return f.writeData(d, uint64(e.off), data[e.off:e.off+4])
		}
	}
	return fmt.Errorf("directory %d has no \"..\"", dirIno)
}

// dirEmpty says whether a directory holds nothing but "." and "..".
func (f *Image2) dirEmpty(dirIno uint32) (bool, error) {
	ents, err := f.List(dirIno)
	if err != nil {
		return false, err
	}
	for _, e := range ents {
		if n := e.Name; n != "." && n != ".." {
			return false, nil
		}
	}
	return true, nil
}
