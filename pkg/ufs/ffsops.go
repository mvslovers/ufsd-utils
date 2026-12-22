package ufs

import (
	"fmt"
	"strings"
)

// ResolvePath walks the directory tree from the root to the inode a path
// names. Symbolic links are not followed.
func (f *Image2) ResolvePath(p string) (uint32, error) {
	cur := uint32(ffsRootIno)
	for _, part := range strings.Split(strings.TrimPrefix(p, "/"), "/") {
		if part == "" || part == "." {
			continue
		}
		next, err := f.lookup(cur, encodeName(part))
		if err != nil {
			return 0, err
		}
		cur = next
	}
	return cur, nil
}

// parentDir resolves the directory that holds the last component of p and
// returns it with its inode and the component.
func (f *Image2) parentDir(p string) (parent uint32, pd *dinode2, name string, err error) {
	parentPath, name := splitPath(p)
	if name == "" {
		return 0, nil, "", fmt.Errorf("invalid path: %q", p)
	}
	if len(name) > ffsMaxName {
		return 0, nil, "", fmt.Errorf("name too long: %q (%d > %d)", name, len(name), ffsMaxName)
	}
	parent, err = f.ResolvePath(parentPath)
	if err != nil {
		return 0, nil, "", fmt.Errorf("parent %q: %w", parentPath, err)
	}
	pd, err = f.readInode(parent)
	if err != nil {
		return 0, nil, "", err
	}
	if pd.Mode&IFMT != IFDIR {
		return 0, nil, "", fmt.Errorf("%q is not a directory", parentPath)
	}
	return parent, pd, name, nil
}

// newInode allocates an inode of the given type below parent and fills the
// fields every new inode has. Owner and group are those of the parent.
func (f *Image2) newInode(parent uint32, pd *dinode2, mode uint16, nlink uint16) (uint32, *dinode2, error) {
	ino, err := f.allocInode(parent/f.ipg, mode&IFMT == IFDIR)
	if err != nil {
		return 0, nil, err
	}
	d := &dinode2{Mode: mode, NLink: nlink, UID: pd.UID, GID: pd.GID}
	d.setTimes(f.now())
	return ino, d, nil
}

// discard gives back an inode that was allocated but never linked, after an
// error. It ignores errors of its own: the first one is the one to report.
func (f *Image2) discard(ino uint32, d *dinode2) {
	if !f.isFastLink(d) {
		f.freeData(d)
	}
	f.freeInode(ino, d.Mode&IFMT == IFDIR)
}

func (f *Image2) exists(dir uint32, name string) bool {
	_, err := f.lookup(dir, encodeName(name))
	return err == nil
}

// MkDir creates a directory. Owner and group come from the parent.
func (f *Image2) MkDir(dirPath string) error {
	parent, pd, name, err := f.parentDir(dirPath)
	if err != nil {
		return err
	}
	if f.exists(parent, name) {
		return fmt.Errorf("%q already exists", dirPath)
	}
	ino, d, err := f.newInode(parent, pd, IFDIR|0755, 2)
	if err != nil {
		return err
	}
	if err := f.initDir(ino, d, parent); err != nil {
		f.discard(ino, d)
		return err
	}
	if err := f.addEntry(parent, pd, encodeName(name), ino, dtDir); err != nil {
		f.discard(ino, d)
		return fmt.Errorf("add dir entry: %w", err)
	}
	pd.NLink++ // the new directory's ".."
	if err := f.writeInode(parent, pd); err != nil {
		return err
	}
	return f.Flush()
}

// initDir allocates the first chunk of a new directory and writes "." and "..".
func (f *Image2) initDir(ino uint32, d *dinode2, parent uint32) error {
	if err := f.grow(ino, d, ffsDirBlk, true); err != nil {
		return err
	}
	chunk := make([]byte, ffsDirBlk)
	putDirent(chunk, ino, dirsiz(1), dtDir, []byte("."))
	putDirent(chunk[dirsiz(1):], parent, ffsDirBlk-dirsiz(1), dtDir, []byte(".."))
	if err := f.writeData(d, 0, chunk); err != nil {
		return err
	}
	d.Size = ffsDirBlk
	return f.writeInode(ino, d)
}

// MkDirAll creates a directory and the missing ones above it.
func (f *Image2) MkDirAll(dirPath string) error {
	current := ""
	for _, part := range strings.Split(strings.Trim(dirPath, "/"), "/") {
		if part == "" {
			continue
		}
		current += "/" + part
		if _, err := f.ResolvePath(current); err != nil {
			if err := f.MkDir(current); err != nil {
				return err
			}
		}
	}
	return nil
}

// CreateFile creates a regular file with the given content. Owner and group
// come from the parent directory.
func (f *Image2) CreateFile(filePath string, data []byte) error {
	parent, pd, name, err := f.parentDir(filePath)
	if err != nil {
		return err
	}
	if f.exists(parent, name) {
		return fmt.Errorf("%q already exists in %q", name, strings.TrimSuffix(filePath, "/"+name))
	}
	ino, d, err := f.newInode(parent, pd, IFREG|0644, 1)
	if err != nil {
		return err
	}
	if err := f.grow(ino, d, uint64(len(data)), false); err != nil {
		f.discard(ino, d)
		return err
	}
	d.Size = uint64(len(data))
	if err := f.writeWhole(d, data); err != nil {
		f.discard(ino, d)
		return err
	}
	if err := f.writeInode(ino, d); err != nil {
		f.discard(ino, d)
		return err
	}
	if err := f.addEntry(parent, pd, encodeName(name), ino, dtReg); err != nil {
		f.discard(ino, d)
		return fmt.Errorf("add dir entry: %w", err)
	}
	return f.Flush()
}

// Symlink creates a symbolic link whose target is stored as given. A target
// shorter than 60 bytes lives in the inode, a longer one in a block.
func (f *Image2) Symlink(target []byte, linkPath string) error {
	if len(target) == 0 || len(target) > SymlinkMax {
		return fmt.Errorf("symbolic link target of %d bytes (1 to %d allowed)", len(target), SymlinkMax)
	}
	parent, pd, name, err := f.parentDir(linkPath)
	if err != nil {
		return err
	}
	if f.exists(parent, name) {
		return fmt.Errorf("%q already exists in %q", name, strings.TrimSuffix(linkPath, "/"+name))
	}
	ino, d, err := f.newInode(parent, pd, IFLNK|0777, 1)
	if err != nil {
		return err
	}
	if uint32(len(target)) < f.sbU32(sbMaxsymlink) {
		d.setFastLink(target)
	} else {
		if err := f.grow(ino, d, uint64(len(target)), false); err != nil {
			f.discard(ino, d)
			return err
		}
		d.Size = uint64(len(target))
		if err := f.writeWhole(d, target); err != nil {
			f.discard(ino, d)
			return err
		}
	}
	if err := f.writeInode(ino, d); err != nil {
		f.discard(ino, d)
		return err
	}
	if err := f.addEntry(parent, pd, encodeName(name), ino, dtLnk); err != nil {
		f.discard(ino, d)
		return fmt.Errorf("add dir entry: %w", err)
	}
	return f.Flush()
}

// ReadFileData reads all data of a regular file.
func (f *Image2) ReadFileData(ino uint32) ([]byte, error) {
	d, err := f.readInode(ino)
	if err != nil {
		return nil, err
	}
	if d.Mode&IFMT != IFREG {
		return nil, fmt.Errorf("inode %d is not a regular file", ino)
	}
	return f.readData(d, 0, d.Size)
}

// ReadLink returns the target of a symbolic link as stored.
func (f *Image2) ReadLink(ino uint32) ([]byte, error) {
	d, err := f.readInode(ino)
	if err != nil {
		return nil, err
	}
	if d.Mode&IFMT != IFLNK {
		return nil, fmt.Errorf("inode %d is not a symbolic link", ino)
	}
	if f.isFastLink(d) {
		return d.fastLink(), nil
	}
	return f.readData(d, 0, d.Size)
}

// dropInode ends one name of an inode: the last name frees the inode and its
// blocks, an earlier one only lowers the link count.
func (f *Image2) dropInode(ino uint32, d *dinode2) error {
	if d.Mode&IFMT != IFDIR && d.NLink > 1 {
		d.NLink--
		return f.writeInode(ino, d)
	}
	if !f.isFastLink(d) {
		if err := f.freeData(d); err != nil {
			return fmt.Errorf("free blocks: %w", err)
		}
	}
	return f.freeInode(ino, d.Mode&IFMT == IFDIR)
}

// Remove deletes a file or symbolic link.
func (f *Image2) Remove(filePath string) error {
	parent, _, name, err := f.parentDir(filePath)
	if err != nil {
		return err
	}
	ino, err := f.lookup(parent, encodeName(name))
	if err != nil {
		return fmt.Errorf("%q: %w", filePath, err)
	}
	d, err := f.readInode(ino)
	if err != nil {
		return err
	}
	if d.Mode&IFMT == IFDIR {
		return fmt.Errorf("%q is a directory (use rm -r)", filePath)
	}
	if _, err := f.removeEntry(parent, encodeName(name)); err != nil {
		return fmt.Errorf("remove dir entry: %w", err)
	}
	if err := f.dropInode(ino, d); err != nil {
		return err
	}
	return f.Flush()
}

// RemoveDir deletes an empty directory.
func (f *Image2) RemoveDir(dirPath string) error {
	parent, _, name, err := f.parentOfTarget(dirPath)
	if err != nil {
		return err
	}
	if err := f.removeDirIn(parent, encodeName(name)); err != nil {
		return fmt.Errorf("%q: %w", dirPath, err)
	}
	return f.Flush()
}

// parentOfTarget is parentDir for a path that must not be the root.
func (f *Image2) parentOfTarget(p string) (uint32, *dinode2, string, error) {
	if strings.Trim(p, "/") == "" {
		return 0, nil, "", fmt.Errorf("cannot remove root directory")
	}
	return f.parentDir(p)
}

// removeDirIn removes the empty directory called name from parent.
func (f *Image2) removeDirIn(parent uint32, name []byte) error {
	ino, err := f.lookup(parent, name)
	if err != nil {
		return err
	}
	d, err := f.readInode(ino)
	if err != nil {
		return err
	}
	if d.Mode&IFMT != IFDIR {
		return fmt.Errorf("not a directory")
	}
	if empty, err := f.dirEmpty(ino); err != nil {
		return err
	} else if !empty {
		return fmt.Errorf("directory is not empty")
	}
	if _, err := f.removeEntry(parent, name); err != nil {
		return fmt.Errorf("remove dir entry: %w", err)
	}
	if err := f.dropInode(ino, d); err != nil {
		return err
	}
	pd, err := f.readInode(parent)
	if err != nil {
		return err
	}
	if pd.NLink > 2 {
		pd.NLink--
	}
	return f.writeInode(parent, pd)
}

// RemoveAll deletes a file or a directory tree.
func (f *Image2) RemoveAll(target string) error {
	parent, _, name, err := f.parentOfTarget(target)
	if err != nil {
		return err
	}
	if err := f.removeTree(parent, encodeName(name)); err != nil {
		return fmt.Errorf("%q: %w", target, err)
	}
	return f.Flush()
}

// removeTree removes name from parent with everything below it.
func (f *Image2) removeTree(parent uint32, name []byte) error {
	ino, err := f.lookup(parent, name)
	if err != nil {
		return err
	}
	d, err := f.readInode(ino)
	if err != nil {
		return err
	}
	if d.Mode&IFMT != IFDIR {
		if _, err := f.removeEntry(parent, name); err != nil {
			return err
		}
		return f.dropInode(ino, d)
	}
	ents, err := f.List(ino)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if n := e.Name; n == "." || n == ".." {
			continue
		}
		if err := f.removeTree(ino, e.Raw); err != nil {
			return err
		}
	}
	return f.removeDirIn(parent, name)
}

// Rename moves oldPath to newPath, like rename(2). An existing newPath is
// replaced if both are not directories, or if both are directories and
// newPath is empty.
func (f *Image2) Rename(oldPath, newPath string) error {
	oldParent, _, oldName, err := f.parentDir(oldPath)
	if err != nil {
		return err
	}
	newParent, _, newName, err := f.parentDir(newPath)
	if err != nil {
		return err
	}
	if oldName == "." || oldName == ".." || newName == "." || newName == ".." {
		return fmt.Errorf("invalid name")
	}
	ino, err := f.lookup(oldParent, encodeName(oldName))
	if err != nil {
		return fmt.Errorf("%q: %w", oldPath, err)
	}
	d, err := f.readInode(ino)
	if err != nil {
		return err
	}
	isDir := d.Mode&IFMT == IFDIR

	if isDir {
		// A directory cannot move below itself.
		for cur := newParent; ; {
			if cur == ino {
				return fmt.Errorf("cannot move %q into itself", oldPath)
			}
			if cur == ffsRootIno {
				break
			}
			up, err := f.lookup(cur, []byte(".."))
			if err != nil {
				return err
			}
			cur = up
		}
	}
	if existing, err := f.lookup(newParent, encodeName(newName)); err == nil {
		if existing == ino {
			return nil
		}
		ed, err := f.readInode(existing)
		if err != nil {
			return err
		}
		eIsDir := ed.Mode&IFMT == IFDIR
		switch {
		case isDir && !eIsDir:
			return fmt.Errorf("%q is not a directory", newPath)
		case !isDir && eIsDir:
			return fmt.Errorf("%q is a directory", newPath)
		case eIsDir:
			if err := f.removeDirIn(newParent, encodeName(newName)); err != nil {
				return fmt.Errorf("%q: %w", newPath, err)
			}
		default:
			if _, err := f.removeEntry(newParent, encodeName(newName)); err != nil {
				return err
			}
			if err := f.dropInode(existing, ed); err != nil {
				return err
			}
		}
	}
	npd, err := f.readInode(newParent)
	if err != nil {
		return err
	}
	if err := f.addEntry(newParent, npd, encodeName(newName), ino, dirType(d.Mode)); err != nil {
		return fmt.Errorf("add dir entry: %w", err)
	}
	if _, err := f.removeEntry(oldParent, encodeName(oldName)); err != nil {
		return fmt.Errorf("remove dir entry: %w", err)
	}
	if isDir && oldParent != newParent {
		if err := f.setDotDot(ino, newParent); err != nil {
			return err
		}
		for _, c := range []struct {
			ino   uint32
			delta int
		}{{oldParent, -1}, {newParent, +1}} {
			pd, err := f.readInode(c.ino)
			if err != nil {
				return err
			}
			if n := int(pd.NLink) + c.delta; n >= 2 {
				pd.NLink = uint16(n)
			}
			if err := f.writeInode(c.ino, pd); err != nil {
				return err
			}
		}
	}
	return f.Flush()
}
