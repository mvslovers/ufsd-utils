package ufs

import (
	"fmt"
	"path"
	"strings"

	"github.com/mvslovers/ufsd-utils/v2/pkg/ebcdic"
)

// MkDir creates a new directory at the given path.
// Owner and group are inherited from the parent directory.
// Parent directories must already exist.
func (img *Image) MkDir(dirPath string) error {
	parentPath, name := splitPath(dirPath)
	if name == "" {
		return fmt.Errorf("invalid path: %q", dirPath)
	}
	if len(name) > NameMax {
		return fmt.Errorf("name too long: %q (%d > %d)", name, len(name), NameMax)
	}

	parentIno, err := img.ResolvePath(parentPath)
	if err != nil {
		return fmt.Errorf("parent %q: %w", parentPath, err)
	}

	// Check parent is a directory
	parentDi, err := img.ReadInode(parentIno)
	if err != nil {
		return err
	}
	if parentDi.Mode&IFMT != IFDIR {
		return fmt.Errorf("%q is not a directory", parentPath)
	}

	// Check name doesn't already exist
	entries, err := img.ReadDir(parentIno)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.NameString() == name {
			return fmt.Errorf("%q already exists", dirPath)
		}
	}

	// Allocate inode and data block
	ino, err := img.AllocInode()
	if err != nil {
		return fmt.Errorf("alloc inode: %w", err)
	}

	block, err := img.AllocBlock()
	if err != nil {
		return fmt.Errorf("alloc block: %w", err)
	}

	now := TimeNow()

	// Write directory data block (. and ..)
	dirBuf := make([]byte, img.blkSize)
	be.PutUint32(dirBuf[0:], ino)
	copy(dirBuf[4:], encodeEBCDIC(".", 60))
	be.PutUint32(dirBuf[64:], parentIno)
	copy(dirBuf[68:], encodeEBCDIC("..", 60))

	if err := img.WriteSector(block, dirBuf); err != nil {
		return fmt.Errorf("write dir block: %w", err)
	}

	// Write new directory inode — inherit owner/group from parent
	di := &DiskInode{
		Mode:     IFDIR | DefaultUmask,
		NLink:    2,
		FileSize: DirentSize * 2,
		CTime:    now,
		MTime:    now,
		ATime:    now,
	}
	di.Owner = parentDi.Owner
	di.Group = parentDi.Group
	di.Addr[0] = block

	if err := img.WriteInode(ino, di); err != nil {
		return fmt.Errorf("write inode: %w", err)
	}

	// Add entry to parent directory
	if err := img.addDirEntry(parentIno, name, ino); err != nil {
		return fmt.Errorf("add dir entry: %w", err)
	}

	// The new directory's ".." is a link to the parent.
	if err := img.adjustDirLinks(parentIno, +1); err != nil {
		return err
	}

	return img.FlushSuperBlock()
}

// adjustDirLinks changes the link count of a directory by delta. The count
// of a directory is 2 plus the number of its subdirectories and never goes
// below 2.
func (img *Image) adjustDirLinks(dirIno uint32, delta int) error {
	di, err := img.ReadInode(dirIno)
	if err != nil {
		return err
	}
	n := int(di.NLink) + delta
	if n < 2 {
		n = 2
	}
	if n > 0xFFFF {
		n = 0xFFFF
	}
	di.NLink = uint16(n)
	return img.WriteInode(dirIno, di)
}

// MkDirAll creates a directory and all missing parent directories,
// similar to `mkdir -p`. Owner/group inherited from each parent.
func (img *Image) MkDirAll(dirPath string) error {
	parts := strings.Split(strings.Trim(dirPath, "/"), "/")
	current := "/"

	for _, part := range parts {
		if part == "" {
			continue
		}
		next := path.Join(current, part)
		if next[0] != '/' {
			next = "/" + next
		}

		_, err := img.ResolvePath(next)
		if err != nil {
			if err := img.MkDir(next); err != nil {
				return err
			}
		}
		current = next
	}
	return nil
}

// CreateFile creates a new file and writes the given data.
// Owner and group are inherited from the parent directory.
// Parent directory must exist.
func (img *Image) CreateFile(filePath string, data []byte) error {
	parentPath, name := splitPath(filePath)
	if name == "" {
		return fmt.Errorf("invalid path: %q", filePath)
	}
	if len(name) > NameMax {
		return fmt.Errorf("name too long: %q (%d > %d)", name, len(name), NameMax)
	}

	parentIno, err := img.ResolvePath(parentPath)
	if err != nil {
		return fmt.Errorf("parent %q: %w", parentPath, err)
	}

	// Check parent is a directory
	parentDi, err := img.ReadInode(parentIno)
	if err != nil {
		return err
	}
	if parentDi.Mode&IFMT != IFDIR {
		return fmt.Errorf("%q is not a directory", parentPath)
	}

	// Check name doesn't already exist
	entries, err := img.ReadDir(parentIno)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.NameString() == name {
			return fmt.Errorf("%q already exists in %q", name, parentPath)
		}
	}

	// Calculate how many blocks we need
	if uint64(len(data)) > 0xFFFFFFFF {
		return fmt.Errorf("file too large: %d bytes (a format 1 file is at most 4 GiB - 1)", len(data))
	}
	dataLen := uint32(len(data))
	nBlocks := (uint64(dataLen) + uint64(img.blkSize) - 1) / uint64(img.blkSize)
	if nBlocks > img.maxFileBlocks() {
		return fmt.Errorf("file too large: %d bytes (%d blocks, max %d)",
			dataLen, nBlocks, img.maxFileBlocks())
	}

	if need := nBlocks + img.pointerBlocks(nBlocks); need > uint64(img.sb.TotalFreeBlock) {
		return fmt.Errorf("no space: %d blocks needed, %d free", need, img.sb.TotalFreeBlock)
	}

	ino, err := img.AllocInode()
	if err != nil {
		return fmt.Errorf("alloc inode: %w", err)
	}
	now := TimeNow()

	// Allocate and write data blocks
	di := &DiskInode{
		Mode:     IFREG | DefaultUmask,
		NLink:    1,
		FileSize: dataLen,
		CTime:    now,
		MTime:    now,
		ATime:    now,
	}
	di.Owner = parentDi.Owner
	di.Group = parentDi.Group

	buf := make([]byte, img.blkSize)
	written := uint32(0)

	// undo what was allocated if something fails half way
	undo := func(err error) error {
		img.freeFileBlocks(di)
		img.FreeInode(ino)
		img.FlushSuperBlock()
		return err
	}

	for i := uint64(0); i < nBlocks; i++ {
		block, err := img.AllocBlock()
		if err != nil {
			return undo(fmt.Errorf("alloc data block %d: %w", i, err))
		}
		if err := img.bmapSet(di, i, block); err != nil {
			return undo(err)
		}

		// Fill block with data
		for j := range buf {
			buf[j] = 0
		}
		chunk := img.blkSize
		if written+chunk > dataLen {
			chunk = dataLen - written
		}
		copy(buf, data[written:written+chunk])
		written += chunk

		if err := img.WriteSector(block, buf); err != nil {
			return undo(fmt.Errorf("write data block %d: %w", i, err))
		}
	}

	// Write inode
	if err := img.WriteInode(ino, di); err != nil {
		return undo(fmt.Errorf("write inode: %w", err))
	}

	// Add entry to parent directory
	if err := img.addDirEntry(parentIno, name, ino); err != nil {
		return undo(fmt.Errorf("add dir entry: %w", err))
	}

	return img.FlushSuperBlock()
}

// ReadFileData reads all data from a regular file inode.
func (img *Image) ReadFileData(ino uint32) ([]byte, error) {
	di, err := img.ReadInode(ino)
	if err != nil {
		return nil, err
	}
	if di.Mode&IFMT != IFREG {
		return nil, fmt.Errorf("inode %d is not a regular file", ino)
	}
	return img.readData(di, uint64(di.FileSize))
}

// ReadLink returns the target of a symbolic link as stored on disk (EBCDIC
// bytes, as UFSD received it from its client).
func (img *Image) ReadLink(ino uint32) ([]byte, error) {
	di, err := img.ReadInode(ino)
	if err != nil {
		return nil, err
	}
	if di.Mode&IFMT != IFLNK {
		return nil, fmt.Errorf("inode %d is not a symbolic link", ino)
	}
	if di.FileSize == 0 || di.FileSize > img.blkSize {
		return nil, fmt.Errorf("inode %d: symbolic link of %d bytes", ino, di.FileSize)
	}
	return img.readData(di, uint64(di.FileSize))
}

// Symlink creates a symbolic link at linkPath whose target is target, given
// as raw bytes (EBCDIC, the way UFSD stores it). The inode is made as UFSD
// 2.0.0 makes it: mode 0xA1FF, one data block at addr[0] that holds the
// target. The target need not exist.
func (img *Image) Symlink(target []byte, linkPath string) error {
	if len(target) == 0 || len(target) > SymlinkMax {
		return fmt.Errorf("symbolic link target of %d bytes (1 to %d allowed)", len(target), SymlinkMax)
	}
	parentPath, name := splitPath(linkPath)
	if name == "" {
		return fmt.Errorf("invalid path: %q", linkPath)
	}
	if len(name) > NameMax {
		return fmt.Errorf("name too long: %q (%d > %d)", name, len(name), NameMax)
	}
	parentIno, err := img.ResolvePath(parentPath)
	if err != nil {
		return fmt.Errorf("parent %q: %w", parentPath, err)
	}
	parentDi, err := img.ReadInode(parentIno)
	if err != nil {
		return err
	}
	if parentDi.Mode&IFMT != IFDIR {
		return fmt.Errorf("%q is not a directory", parentPath)
	}
	if _, err := img.lookup(parentIno, name); err == nil {
		return fmt.Errorf("%q already exists in %q", name, parentPath)
	}

	ino, err := img.AllocInode()
	if err != nil {
		return fmt.Errorf("alloc inode: %w", err)
	}
	block, err := img.AllocBlock()
	if err != nil {
		return fmt.Errorf("alloc block: %w", err)
	}
	buf := make([]byte, img.blkSize)
	copy(buf, target)
	if err := img.WriteSector(block, buf); err != nil {
		return fmt.Errorf("write link block: %w", err)
	}

	now := TimeNow()
	di := &DiskInode{
		Mode:     IFLNK | 0777,
		NLink:    1,
		FileSize: uint32(len(target)),
		CTime:    now,
		MTime:    now,
		ATime:    now,
		Owner:    parentDi.Owner,
		Group:    parentDi.Group,
	}
	di.Addr[0] = block
	if err := img.WriteInode(ino, di); err != nil {
		return fmt.Errorf("write inode: %w", err)
	}
	if err := img.addDirEntry(parentIno, name, ino); err != nil {
		return fmt.Errorf("add dir entry: %w", err)
	}
	return img.FlushSuperBlock()
}

// lookup finds name in directory dirIno and returns its inode number.
func (img *Image) lookup(dirIno uint32, name string) (uint32, error) {
	entries, err := img.ReadDir(dirIno)
	if err != nil {
		return 0, err
	}
	for _, de := range entries {
		if de.NameString() == name {
			return de.InodeNumber, nil
		}
	}
	return 0, fmt.Errorf("%q not found", name)
}

// ResolvePath walks the directory tree from root to find the target inode.
// Exported for use by CLI commands.
func (img *Image) ResolvePath(p string) (uint32, error) {
	if p == "" || p == "/" {
		return InodeRoot, nil
	}
	p = strings.TrimPrefix(p, "/")
	parts := strings.Split(p, "/")
	currentIno := uint32(InodeRoot)

	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			// Read current dir for ".." entry
			entries, err := img.ReadDir(currentIno)
			if err != nil {
				return 0, err
			}
			found := false
			for _, de := range entries {
				if de.NameString() == ".." {
					currentIno = de.InodeNumber
					found = true
					break
				}
			}
			if !found {
				return 0, fmt.Errorf("no '..' in directory")
			}
			continue
		}

		entries, err := img.ReadDir(currentIno)
		if err != nil {
			return 0, fmt.Errorf("reading directory: %w", err)
		}
		found := false
		for _, de := range entries {
			if de.NameString() == part {
				currentIno = de.InodeNumber
				found = true
				break
			}
		}
		if !found {
			return 0, fmt.Errorf("%q not found", part)
		}
	}
	return currentIno, nil
}

// addDirEntry adds a new directory entry to the given directory inode.
// Expands the directory if needed (allocates a new block, and an indirect
// block when the direct blocks are used up).
func (img *Image) addDirEntry(dirIno uint32, name string, childIno uint32) error {
	di, err := img.ReadInode(dirIno)
	if err != nil {
		return err
	}

	nde := img.blkSize / DirentSize
	nBlocks := (uint64(di.FileSize) + uint64(img.blkSize) - 1) / uint64(img.blkSize)
	buf := make([]byte, img.blkSize)

	// Try to find a free slot (inode_number == 0) in existing blocks
	for i := uint64(0); i < nBlocks; i++ {
		sector, err := img.bmap(di, i)
		if err != nil {
			return err
		}
		if sector == 0 {
			continue
		}
		if err := img.ReadSector(sector, buf); err != nil {
			continue
		}

		for j := uint32(0); j < nde; j++ {
			off := j * DirentSize
			ino := be.Uint32(buf[off:])
			if ino == 0 {
				// Free slot — use it
				be.PutUint32(buf[off:], childIno)
				encoded := encodeEBCDIC(name, 60)
				copy(buf[off+4:off+64], encoded)
				return img.WriteSector(sector, buf)
			}
		}
	}

	// No free slot — need to expand directory with a new block
	if nBlocks >= img.maxFileBlocks() || uint64(di.FileSize)+uint64(img.blkSize) > 0xFFFFFFFF {
		return fmt.Errorf("directory full")
	}

	block, err := img.AllocBlock()
	if err != nil {
		return fmt.Errorf("alloc dir block: %w", err)
	}

	// Write the new entry in the new block
	for i := range buf {
		buf[i] = 0
	}
	be.PutUint32(buf[0:], childIno)
	copy(buf[4:64], encodeEBCDIC(name, 60))

	if err := img.WriteSector(block, buf); err != nil {
		return err
	}

	// Update directory inode. bmapSet may allocate an indirect block, which
	// changes the address list, so the inode is written after it.
	if err := img.bmapSet(di, nBlocks, block); err != nil {
		return err
	}
	di.FileSize += img.blkSize
	di.MTime = TimeNow()
	return img.WriteInode(dirIno, di)
}

// Remove deletes a file from the image.
// Returns an error if the path is a directory (use RemoveAll for that).
func (img *Image) Remove(filePath string) error {
	parentPath, name := splitPath(filePath)
	if name == "" {
		return fmt.Errorf("cannot remove root directory")
	}

	parentIno, err := img.ResolvePath(parentPath)
	if err != nil {
		return fmt.Errorf("parent %q: %w", parentPath, err)
	}

	ino, err := img.ResolvePath(filePath)
	if err != nil {
		return fmt.Errorf("%q: %w", filePath, err)
	}

	di, err := img.ReadInode(ino)
	if err != nil {
		return err
	}
	if di.Mode&IFMT == IFDIR {
		return fmt.Errorf("%q is a directory (use rm -r)", filePath)
	}

	if err := img.freeFileBlocks(di); err != nil {
		return fmt.Errorf("free blocks: %w", err)
	}
	if err := img.FreeInode(ino); err != nil {
		return fmt.Errorf("free inode: %w", err)
	}
	if err := img.removeDirEntry(parentIno, name); err != nil {
		return fmt.Errorf("remove dir entry: %w", err)
	}

	return img.FlushSuperBlock()
}

// RemoveDir deletes an empty directory from the image.
// Returns an error if the directory is not empty, is the root, or is not a directory.
func (img *Image) RemoveDir(dirPath string) error {
	parentPath, name := splitPath(dirPath)
	if name == "" {
		return fmt.Errorf("cannot remove root directory")
	}

	parentIno, err := img.ResolvePath(parentPath)
	if err != nil {
		return fmt.Errorf("parent %q: %w", parentPath, err)
	}

	ino, err := img.ResolvePath(dirPath)
	if err != nil {
		return fmt.Errorf("%q: %w", dirPath, err)
	}

	di, err := img.ReadInode(ino)
	if err != nil {
		return err
	}
	if di.Mode&IFMT != IFDIR {
		return fmt.Errorf("%q is not a directory", dirPath)
	}

	// Check directory is empty (only . and ..)
	entries, err := img.ReadDir(ino)
	if err != nil {
		return err
	}
	for _, e := range entries {
		n := e.NameString()
		if n != "." && n != ".." {
			return fmt.Errorf("directory %q is not empty", dirPath)
		}
	}

	if err := img.freeFileBlocks(di); err != nil {
		return fmt.Errorf("free blocks: %w", err)
	}
	if err := img.FreeInode(ino); err != nil {
		return fmt.Errorf("free inode: %w", err)
	}
	if err := img.removeDirEntry(parentIno, name); err != nil {
		return fmt.Errorf("remove dir entry: %w", err)
	}
	if err := img.adjustDirLinks(parentIno, -1); err != nil {
		return err
	}

	return img.FlushSuperBlock()
}

// RemoveAll deletes a file or directory tree recursively.
func (img *Image) RemoveAll(targetPath string) error {
	parentPath, name := splitPath(targetPath)
	if name == "" {
		return fmt.Errorf("cannot remove root directory")
	}

	parentIno, err := img.ResolvePath(parentPath)
	if err != nil {
		return fmt.Errorf("parent %q: %w", parentPath, err)
	}

	ino, err := img.ResolvePath(targetPath)
	if err != nil {
		return fmt.Errorf("%q: %w", targetPath, err)
	}

	di, err := img.ReadInode(ino)
	if err != nil {
		return err
	}

	if di.Mode&IFMT != IFDIR {
		// Regular file — just remove it
		return img.Remove(targetPath)
	}

	// Directory — remove children first (skip . and ..)
	entries, err := img.ReadDir(ino)
	if err != nil {
		return err
	}
	for _, e := range entries {
		childName := e.NameString()
		if childName == "." || childName == ".." {
			continue
		}
		childPath := targetPath
		if !strings.HasSuffix(childPath, "/") {
			childPath += "/"
		}
		childPath += childName

		if err := img.RemoveAll(childPath); err != nil {
			return fmt.Errorf("remove %q: %w", childPath, err)
		}
	}

	// Now remove the empty directory itself
	if err := img.freeFileBlocks(di); err != nil {
		return fmt.Errorf("free dir blocks: %w", err)
	}
	if err := img.FreeInode(ino); err != nil {
		return fmt.Errorf("free dir inode: %w", err)
	}
	if err := img.removeDirEntry(parentIno, name); err != nil {
		return fmt.Errorf("remove dir entry: %w", err)
	}
	if err := img.adjustDirLinks(parentIno, -1); err != nil {
		return err
	}

	return img.FlushSuperBlock()
}

// freeFileBlocks returns all data blocks of an inode to the free block chain:
// the direct blocks and everything below the single, double and triple
// indirect blocks, the indirect blocks included.
func (img *Image) freeFileBlocks(di *DiskInode) error {
	for i := 0; i < NAddrDirect; i++ {
		if di.Addr[i] != 0 {
			if err := img.FreeBlock(di.Addr[i]); err != nil {
				return err
			}
		}
	}
	for level := 1; level <= 3; level++ {
		if err := img.freeTree(di.Addr[NAddrDirect+level-1], level); err != nil {
			return err
		}
	}
	return nil
}

// removeDirEntry removes a directory entry by name from the given directory.
func (img *Image) removeDirEntry(dirIno uint32, name string) error {
	di, err := img.ReadInode(dirIno)
	if err != nil {
		return err
	}

	nde := img.blkSize / DirentSize
	nBlocks := (uint64(di.FileSize) + uint64(img.blkSize) - 1) / uint64(img.blkSize)
	buf := make([]byte, img.blkSize)

	for i := uint64(0); i < nBlocks; i++ {
		sector, err := img.bmap(di, i)
		if err != nil {
			return err
		}
		if sector == 0 {
			continue
		}
		if err := img.ReadSector(sector, buf); err != nil {
			continue
		}
		for j := uint32(0); j < nde; j++ {
			off := j * DirentSize
			ino := be.Uint32(buf[off:])
			if ino == 0 {
				continue
			}
			entryName := decodeEntryName(buf[off+4 : off+64])
			if entryName == name {
				// Zero out the inode number to mark as deleted
				be.PutUint32(buf[off:], 0)
				return img.WriteSector(sector, buf)
			}
		}
	}
	return fmt.Errorf("entry %q not found", name)
}

// decodeEntryName extracts the filename from a 60-byte EBCDIC name field.
func decodeEntryName(b []byte) string {
	return ebcdic.Decode(b)
}

// splitPath returns the parent path and the final component.
// "/foo/bar/baz" -> ("/foo/bar", "baz")
// "/foo" -> ("/", "foo")
func splitPath(p string) (string, string) {
	p = strings.TrimRight(p, "/")
	if p == "" || p == "/" {
		return "/", ""
	}
	dir := path.Dir(p)
	base := path.Base(p)
	if dir == "." {
		dir = "/"
	}
	return dir, base
}

// Rename moves oldPath to newPath, like rename(2). An existing newPath is
// replaced if both are not directories, or if both are directories and
// newPath is empty. A directory that changes its parent gets its ".." entry
// rewritten and the link counts of both parents adjusted.
func (img *Image) Rename(oldPath, newPath string) error {
	oldParentPath, oldName := splitPath(oldPath)
	newParentPath, newName := splitPath(newPath)
	if oldName == "" || newName == "" {
		return fmt.Errorf("cannot rename the root directory")
	}
	if newName == "." || newName == ".." || oldName == "." || oldName == ".." {
		return fmt.Errorf("invalid name")
	}
	if len(newName) > NameMax {
		return fmt.Errorf("name too long: %q (%d > %d)", newName, len(newName), NameMax)
	}
	oldParent, err := img.ResolvePath(oldParentPath)
	if err != nil {
		return fmt.Errorf("parent %q: %w", oldParentPath, err)
	}
	ino, err := img.lookup(oldParent, oldName)
	if err != nil {
		return fmt.Errorf("%q: %w", oldPath, err)
	}
	newParent, err := img.ResolvePath(newParentPath)
	if err != nil {
		return fmt.Errorf("parent %q: %w", newParentPath, err)
	}
	if di, err := img.ReadInode(newParent); err != nil {
		return err
	} else if di.Mode&IFMT != IFDIR {
		return fmt.Errorf("%q is not a directory", newParentPath)
	}
	di, err := img.ReadInode(ino)
	if err != nil {
		return err
	}
	isDir := di.Mode&IFMT == IFDIR

	if isDir {
		// A directory cannot move below itself.
		for cur := newParent; ; {
			if cur == ino {
				return fmt.Errorf("cannot move %q into itself", oldPath)
			}
			if cur == InodeRoot {
				break
			}
			up, err := img.lookup(cur, "..")
			if err != nil {
				return err
			}
			cur = up
		}
	}

	if existing, err := img.lookup(newParent, newName); err == nil {
		if existing == ino {
			return nil
		}
		edi, err := img.ReadInode(existing)
		if err != nil {
			return err
		}
		eIsDir := edi.Mode&IFMT == IFDIR
		switch {
		case isDir && !eIsDir:
			return fmt.Errorf("%q is not a directory", newPath)
		case !isDir && eIsDir:
			return fmt.Errorf("%q is a directory", newPath)
		case eIsDir:
			if err := img.RemoveDir(newPath); err != nil {
				return err
			}
		default:
			if err := img.Remove(newPath); err != nil {
				return err
			}
		}
	}

	if err := img.addDirEntry(newParent, newName, ino); err != nil {
		return fmt.Errorf("add dir entry: %w", err)
	}
	if err := img.removeDirEntry(oldParent, oldName); err != nil {
		return fmt.Errorf("remove dir entry: %w", err)
	}
	if isDir && oldParent != newParent {
		if err := img.setDotDot(ino, newParent); err != nil {
			return err
		}
		if err := img.adjustDirLinks(oldParent, -1); err != nil {
			return err
		}
		if err := img.adjustDirLinks(newParent, +1); err != nil {
			return err
		}
	}
	return img.FlushSuperBlock()
}

// setDotDot rewrites the ".." entry of a directory to point at parent.
func (img *Image) setDotDot(dirIno, parent uint32) error {
	di, err := img.ReadInode(dirIno)
	if err != nil {
		return err
	}
	sector, err := img.bmap(di, 0)
	if err != nil {
		return err
	}
	if sector == 0 {
		return fmt.Errorf("directory %d has no first block", dirIno)
	}
	buf := make([]byte, img.blkSize)
	if err := img.ReadSector(sector, buf); err != nil {
		return err
	}
	be.PutUint32(buf[DirentSize:], parent)
	return img.WriteSector(sector, buf)
}
