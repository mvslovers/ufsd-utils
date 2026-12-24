package ufs

import (
	"fmt"
	"os"
	"time"

	"github.com/mvslovers/ufsd-utils/v2/pkg/ebcdic"
)

// Format is the on-disk format of an image.
type Format int

const (
	// Format1 is the V7-style layout of UFS370 up to UFSD 1.x
	// (internals/ufsdisk-spec.md in the ufsd repository).
	Format1 Format = 1
	// Format2 is the 4.4BSD fast file system in its UFS1 form, big-endian.
	Format2 Format = 2
)

func (f Format) String() string {
	switch f {
	case Format1:
		return "format 1 (UFS370)"
	case Format2:
		return "format 2 (UFS1)"
	}
	return fmt.Sprintf("format %d", int(f))
}

// Stat is what the tools need to know about an inode, whatever the format.
type Stat struct {
	Ino   uint32
	Mode  uint16 // file type and permission bits
	NLink uint32
	Size  uint64
	// Format 2 stores numbers. Format 1 stores names and has no numbers.
	UID, GID uint32
	// Owner and Group are the format 1 names, or the decimal ids of format 2.
	Owner, Group        string
	ATime, MTime, CTime time.Time
	CodePage            uint32 // 0 = system default
}

// IsDir, IsRegular and IsSymlink tell the file type.
func (s *Stat) IsDir() bool     { return s.Mode&IFMT == IFDIR }
func (s *Stat) IsRegular() bool { return s.Mode&IFMT == IFREG }
func (s *Stat) IsSymlink() bool { return s.Mode&IFMT == IFLNK }

// Entry is a directory entry. Raw is the name as stored (EBCDIC); Name is
// the same converted for display.
type Entry struct {
	Ino  uint32
	Name string
	Raw  []byte
}

// FS is an open image of either format. Paths are slash-separated, absolute
// from the root of the image, and in ASCII; names are converted to EBCDIC on
// the way in and out.
type FS interface {
	Format() Format
	Path() string
	Close() error

	Stat(ino uint32) (*Stat, error)
	// List returns the entries of a directory, "." and ".." included.
	List(dirIno uint32) ([]Entry, error)
	ResolvePath(p string) (uint32, error)
	ReadFileData(ino uint32) ([]byte, error)
	// ReadLink returns the target of a symbolic link as stored (EBCDIC).
	ReadLink(ino uint32) ([]byte, error)

	MkDir(p string) error
	MkDirAll(p string) error
	CreateFile(p string, data []byte) error
	// Symlink makes a symbolic link at linkPath; target is stored as given.
	Symlink(target []byte, linkPath string) error
	Remove(p string) error
	RemoveDir(p string) error
	RemoveAll(p string) error
	Rename(oldPath, newPath string) error
}

// Detect tells the format of the image file at path.
func Detect(path string) (Format, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	return detectFile(f, path)
}

func detectFile(f *os.File, path string) (Format, error) {
	var boot [4]byte
	if _, err := f.ReadAt(boot[:], 0); err != nil {
		return 0, fmt.Errorf("read boot block of %s: %w", path, err)
	}
	if be.Uint16(boot[0:2]) == DiskTypeUFS && be.Uint16(boot[0:2])+be.Uint16(boot[2:4]) == 0xFFFF {
		return Format1, nil
	}
	var magic [4]byte
	if _, err := f.ReadAt(magic[:], ffsSBOff+ffsMagicOff); err == nil {
		switch be.Uint32(magic[:]) {
		case ffsMagic:
			return Format2, nil
		case ffsMagicSwapped:
			return 0, fmt.Errorf("%s is a little-endian UFS1 image; format 2 is big-endian (makefs -B be)", path)
		}
	}
	return 0, fmt.Errorf("%s is not a UFS image (neither a format 1 boot block nor a UFS1 superblock)", path)
}

// OpenFS opens an image of either format.
func OpenFS(path string, readOnly bool) (FS, error) {
	format, err := Detect(path)
	if err != nil {
		return nil, err
	}
	if format == Format2 {
		return Open2(path, readOnly)
	}
	return Open(path, readOnly)
}

// CreateOptions describe a new image. Fields that belong to the other
// format are ignored.
type CreateOptions struct {
	Format Format // default Format2

	// BlockSize is the block size: 512 to 8192 for format 1, 4096 or 8192
	// for format 2. Default 4096.
	BlockSize uint32

	// Format 1
	InodePct float64 // percentage of blocks for inodes, default 10
	Owner    string  // root directory owner and group, empty = unowned
	Group    string

	// Format 2
	UID, GID      uint32 // root directory owner
	FragSize      uint32 // default 1024
	BytesPerInode uint32 // one inode per this many bytes, default 8192
	GroupSize     uint32 // bytes in a cylinder group, default 16 MB
}

// CreateImage creates and formats an image file.
func CreateImage(path string, sizeBytes int64, o CreateOptions) (FS, error) {
	if o.Format == 0 {
		o.Format = Format2
	}
	if o.BlockSize == 0 {
		o.BlockSize = DefaultBlockSize
	}
	switch o.Format {
	case Format1:
		return Create(path, sizeBytes, o.BlockSize, o.InodePct, o.Owner, o.Group)
	case Format2:
		return Create2(path, sizeBytes, o)
	}
	return nil, fmt.Errorf("unknown format %d", int(o.Format))
}

// decodeName converts a stored name for display. Unlike ebcdic.Decode it
// keeps trailing blanks, which are part of a name in format 2. The names
// "." and ".." are EBCDIC in a format 2 directory, as UFSD writes them; images
// of earlier builds of this tool hold them in ASCII, and those are accepted
// too.
func decodeName(raw []byte) string {
	if len(raw) == 1 && (raw[0] == '.' || raw[0] == 0x4B) {
		return "."
	}
	if len(raw) == 2 && (raw[0] == '.' && raw[1] == '.' || raw[0] == 0x4B && raw[1] == 0x4B) {
		return ".."
	}
	table := ebcdic.TableEtoA(ebcdic.ActiveCodepage())
	out := make([]byte, len(raw))
	for i, b := range raw {
		out[i] = table[b]
	}
	return string(out)
}

// encodeName converts a path component to the stored form. "." and ".." are
// EBCDIC like every other name.
func encodeName(s string) []byte {
	return ebcdic.EncodeWith(s, 0, ebcdic.TableAtoE(ebcdic.ActiveCodepage()))
}

// Stat and List make the format 1 image an FS.

// Format returns Format1.
func (img *Image) Format() Format { return Format1 }

// Stat returns the attributes of an inode.
func (img *Image) Stat(ino uint32) (*Stat, error) {
	di, err := img.ReadInode(ino)
	if err != nil {
		return nil, err
	}
	owner, group := di.OwnerString(), di.GroupString()
	return &Stat{
		Ino:      ino,
		Mode:     di.Mode,
		NLink:    uint32(di.NLink),
		Size:     uint64(di.FileSize),
		Owner:    owner,
		Group:    group,
		ATime:    di.ATime.ToGo(),
		MTime:    di.MTime.ToGo(),
		CTime:    di.CTime.ToGo(),
		CodePage: uint32(di.CodePage),
	}, nil
}

// List returns the entries of a directory.
func (img *Image) List(dirIno uint32) ([]Entry, error) {
	des, err := img.ReadDir(dirIno)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, len(des))
	for i, de := range des {
		raw := de.Name[:]
		for n := 0; n < len(raw); n++ {
			if raw[n] == 0 {
				raw = raw[:n]
				break
			}
		}
		out[i] = Entry{Ino: de.InodeNumber, Name: de.NameString(), Raw: append([]byte(nil), raw...)}
	}
	return out, nil
}
