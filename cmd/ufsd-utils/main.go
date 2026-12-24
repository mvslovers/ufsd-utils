package main

import (
	"flag"
	"fmt"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/mvslovers/ufsd-utils/v2/pkg/ebcdic"
	"github.com/mvslovers/ufsd-utils/v2/pkg/ufs"
)

// version is set at build time via -ldflags, or read from Go module
// info when installed via `go install`.
var version = ""

func init() {
	if version != "" {
		return
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		version = strings.TrimPrefix(info.Main.Version, "v")
	} else {
		version = "dev"
	}
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}

	switch os.Args[1] {
	case "create":
		cmdCreate(os.Args[2:])
	case "info":
		cmdInfo(os.Args[2:])
	case "ls":
		cmdLs(os.Args[2:])
	case "cp":
		cmdCp(os.Args[2:])
	case "cat":
		cmdCat(os.Args[2:])
	case "mkdir":
		cmdMkdir(os.Args[2:])
	case "rm":
		cmdRm(os.Args[2:])
	case "rmdir":
		cmdRmdir(os.Args[2:])
	case "mv":
		cmdMv(os.Args[2:])
	case "ln":
		cmdLn(os.Args[2:])
	case "convert":
		cmdConvert(os.Args[2:])
	case "upload":
		cmdUpload(os.Args[2:])
	case "version":
		fmt.Printf("ufsd-utils %s\n", version)
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", os.Args[1])
		usage()
		os.Exit(1)
	}
}

func usage() {
	fmt.Print(`ufsd-utils — Host-side tools for UFS370 disk images

Usage:
  ufsd-utils <command> [options] [arguments]

Commands:
  create   Create and format a new UFS370 disk image
  info     Display disk image metadata
  ls       List directory contents
  cp       Copy files between host and image
  cat      Display file contents from image
  mkdir    Create directory in image
  rm       Remove file or directory from image
  rmdir    Remove empty directory from image
  mv       Rename or move a file or directory inside an image
  ln       Create a symbolic link in an image (ln -s)
  convert  Copy a format 1 image into a new format 2 image
  upload   Upload image to MVS dataset via zOSMF API
  version  Show version
  help     Show this help

Examples:
  ufsd-utils create httpd-web.img --size 10M
  ufsd-utils info   httpd-web.img
  ufsd-utils ls -l  httpd-web.img
  ufsd-utils ls -l  httpd-web.img:/css
  ufsd-utils mkdir  httpd-web.img:/css
  ufsd-utils cp     ./index.html httpd-web.img:/index.html
  ufsd-utils cp -r  ./webroot/   httpd-web.img:/
  ufsd-utils cp     httpd-web.img:/index.html ./out.html
  ufsd-utils cat    httpd-web.img:/index.html
  ufsd-utils mv     httpd-web.img:/old.html httpd-web.img:/new.html
  ufsd-utils ln -s  index.html httpd-web.img:/default.html
  ufsd-utils convert --passwd passwd --group group old.img new.img
`)
}

func die(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "error: "+format+"\n", args...)
	os.Exit(1)
}

// --- create ---

func cmdCreate(args []string) {
	fs := flag.NewFlagSet("create", flag.ExitOnError)
	format := fs.Int("format", 2, "Disk format: 2 (UFS1, the default) or 1 (UFS370 of UFSD 1.x)")
	size := fs.String("size", "10M", "Image size (e.g. 1M, 10M, 200M, 1G, 1MB)")
	blksize := fs.Uint("blksize", ufs.DefaultBlockSize, "Block size: 512 to 8192 for format 1, 4096 or 8192 for format 2")
	fs.UintVar(blksize, "blocksize", ufs.DefaultBlockSize, "Block size (alias for --blksize)")
	inodePct := fs.Float64("inodes", 10.0, "Format 1: percentage of blocks for inodes (1 to 50)")
	owner := fs.String("owner", "", "Format 1: root directory owner (default: none — the filesystem is unowned)")
	group := fs.String("group", "", "Format 1: root directory group (default: none)")
	uid := fs.Uint("uid", 0, "Format 2: uid of the root directory")
	gid := fs.Uint("gid", 0, "Format 2: gid of the root directory")
	fragsize := fs.Uint("fragsize", 0, "Format 2: fragment size (default 1024)")
	bpi := fs.Uint("bytes-per-inode", 0, "Format 2: one inode per this many bytes (default 8192)")
	cgsize := fs.String("cg-size", "", "Format 2: size of a cylinder group (default 16M)")

	fs.Usage = func() {
		fmt.Print("Usage: ufsd-utils create [options] <image-file>\n\n")
		fs.PrintDefaults()
	}
	fs.Parse(reorderArgs(args))

	if fs.NArg() < 1 {
		fs.Usage()
		os.Exit(1)
	}
	path := fs.Arg(0)

	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if *format != 1 && *format != 2 {
		die("invalid --format %d (1 or 2)", *format)
	}
	if *format == 2 {
		for _, n := range []string{"inodes", "owner", "group"} {
			if set[n] {
				die("--%s belongs to format 1; format 2 stores numbers (--uid, --gid) and sizes its inodes with --bytes-per-inode", n)
			}
		}
	} else {
		for _, n := range []string{"uid", "gid", "fragsize", "bytes-per-inode", "cg-size"} {
			if set[n] {
				die("--%s belongs to format 2", n)
			}
		}
		// ufs.Create reads 0 as "use the default"; an explicit --inodes 0
		// is a value out of range, not a request for the default
		// (mvslovers/ufsd-utils#29).
		if set["inodes"] && !(*inodePct >= 1 && *inodePct <= 50) {
			die("invalid inode percentage %g (must be between 1 and 50)", *inodePct)
		}
	}

	// No owner unless one was asked for (mvslovers/ufsd#62). Deriving it
	// from the OS user made the image depend on who ran the tool, which
	// is exactly what UFSFMT dropped when it removed the ACEE lookup, and
	// it made two runs of the same command produce different bytes.

	sizeBytes, err := parseSize(*size)
	if err != nil {
		die("invalid --size: %v", err)
	}
	opts := ufs.CreateOptions{
		Format:        ufs.Format(*format),
		BlockSize:     uint32(*blksize),
		InodePct:      *inodePct,
		Owner:         *owner,
		Group:         *group,
		UID:           uint32(*uid),
		GID:           uint32(*gid),
		FragSize:      uint32(*fragsize),
		BytesPerInode: uint32(*bpi),
	}
	if *cgsize != "" {
		n, err := parseSize(*cgsize)
		if err != nil || n > 1<<30 {
			die("invalid --cg-size %q", *cgsize)
		}
		opts.GroupSize = uint32(n)
	}

	if *format == 1 {
		fmt.Printf("Creating %s (%s, format 1, blksize=%d, inodes=%.1f%%)\n",
			path, *size, *blksize, *inodePct)
	} else {
		fmt.Printf("Creating %s (%s, format 2, blksize=%d)\n", path, *size, *blksize)
	}

	img, err := ufs.CreateImage(path, sizeBytes, opts)
	if err != nil {
		die("%v", err)
	}
	defer img.Close()

	switch v := img.(type) {
	case *ufs.Image:
		sb := v.SB()
		bs := v.BlkSize()
		inodeBlocks := sb.DataBlockStart - ufs.IListSector
		totalInodes := inodeBlocks * sb.InodesPerBlock

		fmt.Printf("  Volume size:     %d blocks (%.2f MB)\n",
			sb.VolumeSize, float64(sb.VolumeSize)*float64(bs)/1048576.0)
		fmt.Printf("  Block size:      %d bytes\n", bs)
		fmt.Printf("  Inode blocks:    %d (%d inodes)\n", inodeBlocks, totalInodes)
		fmt.Printf("  Data blocks:     %d (free: %d)\n",
			sb.VolumeSize-sb.DataBlockStart, sb.TotalFreeBlock)
		fmt.Printf("  Root owner:      %s/%s\n", ownerText(*owner), ownerText(*group))
		fmt.Println("  Format:          UFS370 v1 (time64 timestamps)")
	case *ufs.Image2:
		g := v.Geometry()
		fmt.Printf("  Volume size:     %d blocks (%.2f MB)\n",
			g.Fragments*uint64(g.FragSize)/uint64(g.BlockSize), float64(g.Fragments)*float64(g.FragSize)/1048576.0)
		fmt.Printf("  Block size:      %d bytes, fragment size %d bytes\n", g.BlockSize, g.FragSize)
		fmt.Printf("  Cylinder groups: %d of %d blocks, %d inodes each\n",
			g.Groups, g.FragsPerGroup/(g.BlockSize/g.FragSize), g.InodesPerGroup)
		fmt.Printf("  Free:            %d blocks, %d fragments, %d inodes\n", g.FreeBlocks, g.FreeFrags, g.FreeInodes)
		fmt.Printf("  Root owner:      uid %d, gid %d\n", *uid, *gid)
		fmt.Println("  Format:          UFS1 (format 2), big-endian")
	}
	printUploadHint(path)
	fmt.Println("Done.")
}

// --- info ---

func cmdInfo(args []string) {
	fs := flag.NewFlagSet("info", flag.ExitOnError)
	fs.Usage = func() { fmt.Print("Usage: ufsd-utils info <image-file>\n") }
	fs.Parse(reorderArgs(args))

	if fs.NArg() < 1 {
		fs.Usage()
		os.Exit(1)
	}

	img, err := ufs.OpenFS(fs.Arg(0), true)
	if err != nil {
		die("%v", err)
	}
	defer img.Close()

	switch v := img.(type) {
	case *ufs.Image:
		infoFormat1(fs.Arg(0), v)
	case *ufs.Image2:
		infoFormat2(fs.Arg(0), v)
	}
	printUploadHint(fs.Arg(0))
}

func infoFormat1(path string, img *ufs.Image) {
	boot := img.Boot()
	ext := img.BootExtension()
	sb := img.SB()
	blk := img.BlkSize()

	inodeBlocks := sb.DataBlockStart - ufs.IListSector
	totalInodes := inodeBlocks * sb.InodesPerBlock
	freeInodes := sb.TotalFreeInode
	usedInodes := totalInodes - freeInodes
	dataBlocks := sb.VolumeSize - sb.DataBlockStart
	freeBlocks := sb.TotalFreeBlock
	usedBlocks := dataBlocks - freeBlocks

	fmt.Printf("Image:           %s\n", path)
	fmt.Printf("Format:          1 (UFS370 v%d)\n", ext.Version)
	fmt.Printf("Block size:      %d bytes\n", blk)
	fmt.Printf("Boot type:       %d (check: 0x%04X)\n", boot.Type, boot.Check)

	if ext.Version >= ufs.BootVersion1 {
		ct := time.UnixMilli(int64(ext.CreateTime))
		ut := time.UnixMilli(int64(ext.UpdateTime))
		fmt.Printf("Created:         %s\n", ct.UTC().Format("2006-01-02 15:04:05 UTC"))
		fmt.Printf("Updated:         %s\n", ut.UTC().Format("2006-01-02 15:04:05 UTC"))
	}

	fmt.Println()
	fmt.Printf("Volume size:     %d blocks (%.2f MB)\n",
		sb.VolumeSize, float64(sb.VolumeSize)*float64(blk)/1048576.0)
	fmt.Printf("Data blocks:     %d total, %d used, %d free (%.1f%% used)\n",
		dataBlocks, usedBlocks, freeBlocks,
		float64(usedBlocks)*100.0/float64(dataBlocks))
	fmt.Printf("Inodes:          %d total, %d used, %d free (%.1f%% used)\n",
		totalInodes, usedInodes, freeInodes,
		float64(usedInodes)*100.0/float64(totalInodes))
	fmt.Printf("Inode blocks:    %d (sector %d..%d)\n",
		inodeBlocks, ufs.IListSector, sb.DataBlockStart-1)
	fmt.Printf("Data start:      sector %d\n", sb.DataBlockStart)

	root, err := img.ReadInode(ufs.InodeRoot)
	if err == nil {
		owner := ebcdic.Decode(root.Owner[:])
		group := ebcdic.Decode(root.Group[:])
		fmt.Println()
		fmt.Printf("Root inode:      %d\n", ufs.InodeRoot)
		fmt.Printf("Root owner:      %s\n", ownerText(owner))
		fmt.Printf("Root group:      %s\n", ownerText(group))
		fmt.Printf("Root mode:       %04o\n", root.Mode&0xFFF)
		fmt.Printf("Root nlink:      %d\n", root.NLink)
		fmt.Printf("Root size:       %d bytes\n", root.FileSize)
		if !root.MTime.IsZero() {
			fmt.Printf("Root mtime:      %s\n", root.MTime.ToGo().UTC().Format("2006-01-02 15:04:05 UTC"))
		}
	}
}

func infoFormat2(path string, img *ufs.Image2) {
	g := img.Geometry()
	blocks := g.Fragments * uint64(g.FragSize) / uint64(g.BlockSize)
	dataFrags := g.DataFrags
	freeFrags := g.FreeBlocks*uint64(g.BlockSize/g.FragSize) + g.FreeFrags
	totalInodes := uint64(g.Groups) * uint64(g.InodesPerGroup)

	fmt.Printf("Image:           %s\n", path)
	fmt.Printf("Format:          2 (UFS1, big-endian)\n")
	fmt.Printf("Block size:      %d bytes, fragment size %d bytes\n", g.BlockSize, g.FragSize)
	if g.Label != "" {
		fmt.Printf("Label:           %s\n", g.Label)
	}
	fmt.Printf("Written:         %s\n", g.Created.UTC().Format("2006-01-02 15:04:05 UTC"))
	fmt.Println()
	fmt.Printf("Volume size:     %d blocks (%.2f MB)\n",
		blocks, float64(g.Fragments)*float64(g.FragSize)/1048576.0)
	fmt.Printf("Cylinder groups: %d of %d blocks (%.2f MB)\n", g.Groups,
		g.FragsPerGroup/(g.BlockSize/g.FragSize),
		float64(g.FragsPerGroup)*float64(g.FragSize)/1048576.0)
	fmt.Printf("Data space:      %d fragments, %d free (%.1f%% used)\n",
		dataFrags, freeFrags, float64(dataFrags-freeFrags)*100.0/float64(dataFrags))
	fmt.Printf("Free:            %d blocks, %d single fragments\n", g.FreeBlocks, g.FreeFrags)
	fmt.Printf("Inodes:          %d total, %d used, %d free (%.1f%% used)\n",
		totalInodes, totalInodes-g.FreeInodes, g.FreeInodes,
		float64(totalInodes-g.FreeInodes)*100.0/float64(totalInodes))
	fmt.Printf("Directories:     %d\n", g.Dirs)
	fmt.Printf("Reserved:        %d%% (not enforced by this tool)\n", g.MinFree)

	if root, err := img.Stat(ufs.InodeRoot); err == nil {
		fmt.Println()
		fmt.Printf("Root inode:      %d\n", ufs.InodeRoot)
		fmt.Printf("Root owner:      uid %d, gid %d\n", root.UID, root.GID)
		fmt.Printf("Root mode:       %04o\n", root.Mode&0xFFF)
		fmt.Printf("Root nlink:      %d\n", root.NLink)
		fmt.Printf("Root size:       %d bytes\n", root.Size)
		fmt.Printf("Root mtime:      %s\n", root.MTime.UTC().Format("2006-01-02 15:04:05 UTC"))
	}
}

// --- ls ---

func cmdLs(args []string) {
	fs := flag.NewFlagSet("ls", flag.ExitOnError)
	long := fs.Bool("l", false, "Long format")
	fs.Usage = func() { fmt.Print("Usage: ufsd-utils ls [-l] <image[:/path]>\n") }
	fs.Parse(reorderArgs(args))

	if fs.NArg() < 1 {
		fs.Usage()
		os.Exit(1)
	}

	imgPath, dirPath := parseImagePath(fs.Arg(0))
	// Support legacy two-arg form: ls image.img /path
	if fs.NArg() > 1 {
		dirPath = fs.Arg(1)
	}

	img, err := ufs.OpenFS(imgPath, true)
	if err != nil {
		die("%v", err)
	}
	defer img.Close()

	dirIno, err := img.ResolvePath(dirPath)
	if err != nil {
		die("path %q: %v", dirPath, err)
	}

	entries, err := img.List(dirIno)
	if err != nil {
		die("%v", err)
	}

	for _, de := range entries {
		name := de.Name
		if !*long {
			fmt.Println(name)
			continue
		}

		st, err := img.Stat(de.Ino)
		if err != nil {
			fmt.Printf("??????????  ? ?        ?               ? %s\n", name)
			continue
		}

		if st.IsSymlink() {
			if target, err := img.ReadLink(de.Ino); err == nil {
				name += " -> " + ebcdic.Decode(target)
			}
		}

		fmt.Printf("%s %3d %-8s %-8s %10d %s %s\n",
			formatMode(st.Mode), st.NLink, st.Owner, st.Group, st.Size,
			st.MTime.UTC().Format("2006 Jan 02 15:04"), name)
	}
}

// --- helpers ---

// --- cp ---

func cmdCp(args []string) {
	fs := flag.NewFlagSet("cp", flag.ExitOnError)
	recursive := fs.Bool("r", false, "Copy directories recursively")
	text := fs.Bool("t", false, "Text mode: convert ASCII<->EBCDIC (auto-detected by extension if not set)")
	binary := fs.Bool("b", false, "Binary mode: no conversion")

	fs.Usage = func() {
		fmt.Print(`Usage:
  ufsd-utils cp [options] <source> <dest>

Copy files between host filesystem and UFS370 disk image.
Image paths use the format: image.img:/path/in/image
Owner/group are inherited from the target directory in the image.

Directions:
  host -> image:  ufsd-utils cp ./file.html image.img:/file.html
  image -> host:  ufsd-utils cp image.img:/file.html ./file.html
  recursive:      ufsd-utils cp -r ./webroot/ image.img:/

Text mode (-t) converts ASCII->EBCDIC when copying to image, and
EBCDIC->ASCII when copying from image. Auto-detected for common
extensions (.html, .txt, .css, .js, .xml, .json, .csv, .sh, .c, .h).
Use -b to force binary (no conversion).

Options:
`)
		fs.PrintDefaults()
	}
	fs.Parse(reorderArgs(args))

	if fs.NArg() < 2 {
		fs.Usage()
		os.Exit(1)
	}

	src := fs.Arg(0)
	dst := fs.Arg(1)

	srcImg, srcPath := parseImgPath(src)
	dstImg, dstPath := parseImgPath(dst)

	if srcImg != "" && dstImg != "" {
		die("cannot copy between two images (yet)")
	}
	if srcImg == "" && dstImg == "" {
		die("one of source or dest must be an image path (image.img:/path)")
	}

	if dstImg != "" {
		// Host -> Image
		cpHostToImage(src, dstImg, dstPath, *recursive, *text, *binary)
	} else {
		// Image -> Host
		cpImageToHost(srcImg, srcPath, dst, *text, *binary)
	}
}

func cpHostToImage(hostPath, imgFile, imgPath string, recursive, textMode, binaryMode bool) {
	img, err := ufs.OpenFS(imgFile, false)
	if err != nil {
		die("%v", err)
	}
	defer img.Close()

	info, err := os.Stat(hostPath)
	if err != nil {
		die("%v", err)
	}

	if info.IsDir() {
		if !recursive {
			die("%s is a directory (use -r)", hostPath)
		}
		cpDirToImage(img, hostPath, imgPath, textMode, binaryMode, "")
		return
	}

	// Single file
	data, err := os.ReadFile(hostPath)
	if err != nil {
		die("read %s: %v", hostPath, err)
	}

	if shouldConvertText(hostPath, textMode, binaryMode) {
		ebcdic.EncodeBytes(data)
	}

	// If imgPath ends with /, append the source filename
	if strings.HasSuffix(imgPath, "/") || imgPath == "/" {
		imgPath = imgPath + filepath_base(hostPath)
	}

	if err := img.CreateFile(imgPath, data); err != nil {
		die("create %s: %v", imgPath, err)
	}
	fmt.Printf("  %s -> %s:%s (%d bytes)\n", hostPath, img.Path(), imgPath, len(data))
}

func cpDirToImage(img ufs.FS, hostDir, imgDir string, textMode, binaryMode bool, indent string) {
	entries, err := os.ReadDir(hostDir)
	if err != nil {
		die("read dir %s: %v", hostDir, err)
	}

	// Ensure target directory exists
	if imgDir != "/" {
		img.MkDirAll(imgDir)
	}

	for _, e := range entries {
		hostPath := hostDir + "/" + e.Name()
		imgPath := imgDir
		if !strings.HasSuffix(imgPath, "/") {
			imgPath += "/"
		}
		imgPath += e.Name()

		if e.IsDir() {
			fmt.Printf("%s  mkdir %s\n", indent, imgPath)
			if err := img.MkDirAll(imgPath); err != nil {
				fmt.Fprintf(os.Stderr, "  warning: mkdir %s: %v\n", imgPath, err)
				continue
			}
			cpDirToImage(img, hostPath, imgPath, textMode, binaryMode, indent+"  ")
			continue
		}

		data, err := os.ReadFile(hostPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "  warning: read %s: %v\n", hostPath, err)
			continue
		}

		isText := shouldConvertText(hostPath, textMode, binaryMode)
		if isText {
			ebcdic.EncodeBytes(data)
		}

		if err := img.CreateFile(imgPath, data); err != nil {
			fmt.Fprintf(os.Stderr, "  warning: create %s: %v\n", imgPath, err)
			continue
		}

		mode := "bin"
		if isText {
			mode = "txt"
		}
		fmt.Printf("%s  %s -> %s (%d bytes, %s)\n", indent, e.Name(), imgPath, len(data), mode)
	}
}

func cpImageToHost(imgFile, imgPath, hostPath string, textMode, binaryMode bool) {
	img, err := ufs.OpenFS(imgFile, true)
	if err != nil {
		die("%v", err)
	}
	defer img.Close()

	ino, err := img.ResolvePath(imgPath)
	if err != nil {
		die("resolve %s: %v", imgPath, err)
	}

	data, err := img.ReadFileData(ino)
	if err != nil {
		die("read %s: %v", imgPath, err)
	}

	if shouldConvertText(imgPath, textMode, binaryMode) {
		ebcdic.DecodeBytes(data)
	}

	if err := os.WriteFile(hostPath, data, 0644); err != nil {
		die("write %s: %v", hostPath, err)
	}
	fmt.Printf("  %s:%s -> %s (%d bytes)\n", imgFile, imgPath, hostPath, len(data))
}

// --- cat ---

func cmdCat(args []string) {
	fs := flag.NewFlagSet("cat", flag.ExitOnError)
	binary := fs.Bool("b", false, "Binary mode: no EBCDIC->ASCII conversion")
	fs.Usage = func() { fmt.Print("Usage: ufsd-utils cat [-b] <image[:/path]>\n") }
	fs.Parse(reorderArgs(args))

	if fs.NArg() < 1 {
		fs.Usage()
		os.Exit(1)
	}

	imgFile, imgPath := parseImagePath(fs.Arg(0))

	img, err := ufs.OpenFS(imgFile, true)
	if err != nil {
		die("%v", err)
	}
	defer img.Close()

	ino, err := img.ResolvePath(imgPath)
	if err != nil {
		die("resolve %s: %v", imgPath, err)
	}

	data, err := img.ReadFileData(ino)
	if err != nil {
		die("read %s: %v", imgPath, err)
	}

	if !*binary {
		ebcdic.DecodeBytes(data)
	}

	os.Stdout.Write(data)
}

// --- mkdir ---

func cmdMkdir(args []string) {
	fs := flag.NewFlagSet("mkdir", flag.ExitOnError)
	parents := fs.Bool("p", false, "Create parent directories as needed")
	fs.Usage = func() { fmt.Print("Usage: ufsd-utils mkdir [-p] <image[:/path]>\n") }
	fs.Parse(reorderArgs(args))

	if fs.NArg() < 1 {
		fs.Usage()
		os.Exit(1)
	}

	imgFile, imgPath := parseImagePath(fs.Arg(0))

	img, err := ufs.OpenFS(imgFile, false)
	if err != nil {
		die("%v", err)
	}
	defer img.Close()

	if *parents {
		err = img.MkDirAll(imgPath)
	} else {
		err = img.MkDir(imgPath)
	}
	if err != nil {
		die("%v", err)
	}
	fmt.Printf("  created %s\n", imgPath)
}

// --- rm ---

func cmdRm(args []string) {
	fs := flag.NewFlagSet("rm", flag.ExitOnError)
	recursive := fs.Bool("r", false, "Remove directories recursively")
	fs.Usage = func() { fmt.Print("Usage: ufsd-utils rm [-r] <image[:/path]>\n") }
	fs.Parse(reorderArgs(args))

	if fs.NArg() < 1 {
		fs.Usage()
		os.Exit(1)
	}

	imgFile, imgPath := parseImagePath(fs.Arg(0))

	img, err := ufs.OpenFS(imgFile, false)
	if err != nil {
		die("%v", err)
	}
	defer img.Close()

	if *recursive {
		err = img.RemoveAll(imgPath)
	} else {
		err = img.Remove(imgPath)
	}
	if err != nil {
		die("%v", err)
	}
	fmt.Printf("  removed %s\n", imgPath)
}

// --- rmdir ---

func cmdRmdir(args []string) {
	fs := flag.NewFlagSet("rmdir", flag.ExitOnError)
	fs.Usage = func() { fmt.Print("Usage: ufsd-utils rmdir <image[:/path]>\n") }
	fs.Parse(reorderArgs(args))

	if fs.NArg() < 1 {
		fs.Usage()
		os.Exit(1)
	}

	imgFile, imgPath := parseImagePath(fs.Arg(0))

	img, err := ufs.OpenFS(imgFile, false)
	if err != nil {
		die("%v", err)
	}
	defer img.Close()

	if err := img.RemoveDir(imgPath); err != nil {
		die("%v", err)
	}
	fmt.Printf("  removed %s\n", imgPath)
}

// --- mv ---

func cmdMv(args []string) {
	fs := flag.NewFlagSet("mv", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Print("Usage: ufsd-utils mv <image:/source> <image:/destination>\n\n" +
			"Both paths are in the same image. If the destination is an existing\n" +
			"directory, the source is moved into it.\n")
	}
	fs.Parse(reorderArgs(args))

	if fs.NArg() != 2 {
		fs.Usage()
		os.Exit(1)
	}
	srcImg, srcPath := parseImgPath(fs.Arg(0))
	dstImg, dstPath := parseImgPath(fs.Arg(1))
	if srcImg == "" || dstImg == "" {
		die("source and destination must be image paths (image.img:/path)")
	}
	if srcImg != dstImg {
		die("cannot move between two images")
	}

	img, err := ufs.OpenFS(srcImg, false)
	if err != nil {
		die("%v", err)
	}
	defer img.Close()

	// Into an existing directory, like mv(1).
	if ino, err := img.ResolvePath(dstPath); err == nil {
		if st, err := img.Stat(ino); err == nil && st.IsDir() {
			dstPath = strings.TrimRight(dstPath, "/") + "/" + filepath_base(srcPath)
		}
	}
	if err := img.Rename(srcPath, dstPath); err != nil {
		die("%v", err)
	}
	fmt.Printf("  %s -> %s\n", srcPath, dstPath)
}

// --- ln ---

func cmdLn(args []string) {
	fs := flag.NewFlagSet("ln", flag.ExitOnError)
	symbolic := fs.Bool("s", false, "Make a symbolic link (the only kind supported)")
	fs.Usage = func() {
		fmt.Print("Usage: ufsd-utils ln -s <target> <image:/linkname>\n\n" +
			"The target is stored as given; it need not exist.\n")
	}
	fs.Parse(reorderArgs(args))

	if fs.NArg() != 2 || !*symbolic {
		fs.Usage()
		os.Exit(1)
	}
	target := fs.Arg(0)
	imgFile, imgPath := parseImgPath(fs.Arg(1))
	if imgFile == "" {
		die("the link name must be an image path (image.img:/path)")
	}

	img, err := ufs.OpenFS(imgFile, false)
	if err != nil {
		die("%v", err)
	}
	defer img.Close()

	if err := img.Symlink(ebcdic.Encode(target, 0), imgPath); err != nil {
		die("%v", err)
	}
	fmt.Printf("  %s -> %s\n", imgPath, target)
}

// --- convert ---

func cmdConvert(args []string) {
	fs := flag.NewFlagSet("convert", flag.ExitOnError)
	passwd := fs.String("passwd", "", "passwd file (name:x:uid:gid:...) that maps the owner names to uids")
	group := fs.String("group", "", "group file (name:x:gid:...) that maps the group names to gids")
	nobody := fs.Bool("nobody", false, "map names that are in no file to uid and gid 65534 instead of failing")
	size := fs.String("size", "", "size of the new image (default: the size of the old one)")
	blksize := fs.Uint("blksize", 0, "block size of the new image: 4096 (default) or 8192")
	fragsize := fs.Uint("fragsize", 0, "fragment size of the new image (default 1024)")
	bpi := fs.Uint("bytes-per-inode", 0, "one inode per this many bytes (default: 8192, fewer if the old image needs more inodes)")
	cgsize := fs.String("cg-size", "", "size of a cylinder group (default 16M)")

	fs.Usage = func() {
		fmt.Print(`Usage: ufsd-utils convert [options] <old-image> <new-image>

Copy a format 1 image into a new format 2 image: the same tree with the same
names, file contents, symbolic links, hard links and permissions. The old
image is not changed. The new image must not exist.

Format 1 names the owner and the group of a file; format 2 numbers them. The
names are looked up in the passwd file (as user names, without regard to
case) and the group file. A group name that the group file does not know is
looked up in the passwd file too. A file without an owner or group (as made by
"create" without --owner) becomes owned by root. A name that no file knows
makes the conversion fail, naming every such name, unless --nobody is given.

Times are converted to seconds and nanoseconds; a time later than January
2038 does not fit and becomes the last second of 2038.

Options:
`)
		fs.PrintDefaults()
	}
	fs.Parse(reorderArgs(args))
	if fs.NArg() != 2 {
		fs.Usage()
		os.Exit(1)
	}

	var opts ufs.ConvertOptions
	if *passwd != "" {
		f, err := os.Open(*passwd)
		if err != nil {
			die("%v", err)
		}
		opts.Passwd, err = ufs.ParsePasswd(f)
		f.Close()
		if err != nil {
			die("%s: %v", *passwd, err)
		}
	}
	if *group != "" {
		f, err := os.Open(*group)
		if err != nil {
			die("%v", err)
		}
		opts.Group, err = ufs.ParseGroup(f)
		f.Close()
		if err != nil {
			die("%s: %v", *group, err)
		}
	}
	opts.Nobody = *nobody
	if *size != "" {
		n, err := parseSize(*size)
		if err != nil {
			die("invalid --size: %v", err)
		}
		opts.Size = n
	}
	opts.Create.BlockSize = uint32(*blksize)
	opts.Create.FragSize = uint32(*fragsize)
	opts.Create.BytesPerInode = uint32(*bpi)
	if *cgsize != "" {
		n, err := parseSize(*cgsize)
		if err != nil || n > 1<<30 {
			die("invalid --cg-size %q", *cgsize)
		}
		opts.Create.GroupSize = uint32(n)
	}

	oldPath, newPath := fs.Arg(0), fs.Arg(1)
	if f, err := ufs.Detect(oldPath); err != nil {
		die("%v", err)
	} else if f != ufs.Format1 {
		die("%s is a %v image; convert reads format 1", oldPath, f)
	}
	src, err := ufs.Open(oldPath, true)
	if err != nil {
		die("%v", err)
	}
	defer src.Close()

	fmt.Printf("Converting %s to %s\n", oldPath, newPath)
	res, err := ufs.Convert(src, newPath, opts)
	if err != nil {
		die("%v", err)
	}
	g := res.Geometry
	fmt.Printf("  Directories:     %d\n", res.Dirs)
	fmt.Printf("  Files:           %d (%d bytes)\n", res.Files, res.Bytes)
	fmt.Printf("  Symbolic links:  %d\n", res.Symlinks)
	fmt.Printf("  Hard links:      %d\n", res.HardLinks)
	fmt.Printf("  New image:       %.2f MB, %d cylinder groups, %d inodes (%d free)\n",
		float64(res.Size)/1048576.0, g.Groups, uint64(g.Groups)*uint64(g.InodesPerGroup), g.FreeInodes)
	if len(res.ToNobody) > 0 {
		fmt.Printf("  Mapped to nobody (65534): %s\n", strings.Join(res.ToNobody, ", "))
	}
	if res.TimesClamped > 0 {
		fmt.Printf("  Warning: %d times after January 2038 became 2038-01-19 03:14:07 UTC\n", res.TimesClamped)
	}
	for _, sk := range res.Skipped {
		fmt.Fprintf(os.Stderr, "  warning: not converted: %s\n", sk)
	}
	printUploadHint(newPath)
	fmt.Println("Done.")
}

// --- helpers ---

// parseImagePath splits an image path argument into image file and internal path.
// Used by commands where the argument is always an image (ls, cat, mkdir).
// Handles all forms: "img", "img:", "img:/", "img:/path".
func parseImagePath(arg string) (string, string) {
	idx := strings.Index(arg, ":")
	if idx < 1 {
		return arg, "/"
	}
	p := arg[idx+1:]
	if p == "" || p == "/" {
		return arg[:idx], "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return arg[:idx], p
}

// parseImgPath splits "image.img:/path" into ("image.img", "/path").
// Returns ("", arg) if no colon-separator found. Used by cp where the
// colon distinguishes image paths from host paths.
func parseImgPath(arg string) (string, string) {
	idx := strings.Index(arg, ":")
	if idx < 1 {
		return "", arg
	}
	p := arg[idx+1:]
	if p == "" || p == "/" {
		return arg[:idx], "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return arg[:idx], p
}

// shouldConvertText returns true if the file should be converted between
// ASCII and EBCDIC based on flags and file extension.
func shouldConvertText(path string, textFlag, binaryFlag bool) bool {
	if binaryFlag {
		return false
	}
	if textFlag {
		return true
	}
	// Auto-detect by extension
	ext := strings.ToLower(filepath_ext(path))
	switch ext {
	case ".html", ".htm", ".txt", ".css", ".js", ".xml", ".json",
		".csv", ".sh", ".c", ".h", ".s", ".md", ".cfg", ".conf",
		".toml", ".yaml", ".yml", ".ini", ".log", ".jcl", ".proc":
		return true
	}
	return false
}

// filepath_base returns the last element of path (like filepath.Base but
// without importing path/filepath to keep it simple).
func filepath_base(p string) string {
	if p == "" {
		return "."
	}
	// Strip trailing slashes
	for len(p) > 1 && p[len(p)-1] == '/' {
		p = p[:len(p)-1]
	}
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

// filepath_ext returns the file extension including the dot.
func filepath_ext(p string) string {
	base := filepath_base(p)
	if i := strings.LastIndex(base, "."); i >= 0 {
		return base[i:]
	}
	return ""
}

func printUploadHint(imgPath string) {
	fmt.Println()
	fmt.Printf("  Upload to MVS:  ufsd-utils upload %s --dsn YOUR.DATASET.NAME\n", imgPath)
}

// reorderArgs moves flags (--foo, -f, --foo=bar) before positional args,
// so that `create file.img --size 1M` works like `create --size 1M file.img`.
// Go's flag package stops parsing at the first non-flag argument.
func reorderArgs(args []string) []string {
	var flags, positional []string
	i := 0
	for i < len(args) {
		if strings.HasPrefix(args[i], "-") {
			flags = append(flags, args[i])
			// If it's not --key=value, the next arg is the value
			if !strings.Contains(args[i], "=") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				flags = append(flags, args[i])
			}
		} else {
			positional = append(positional, args[i])
		}
		i++
	}
	return append(flags, positional...)
}

// ownerText renders an owner or group for a report. An unowned filesystem
// has to say so: printing nothing there reads as a missing value rather
// than as the legitimate one it is (mvslovers/ufsd#62). It matches what
// UFSFMT prints for the same field.
func ownerText(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

func formatMode(mode uint16) string {
	var buf [10]byte
	switch mode & ufs.IFMT {
	case ufs.IFDIR: buf[0] = 'd'
	case ufs.IFLNK: buf[0] = 'l'
	case ufs.IFCHR: buf[0] = 'c'
	case ufs.IFBLK: buf[0] = 'b'
	case ufs.IFIFO: buf[0] = 'p'
	case ufs.IFSCK: buf[0] = 's'
	default:         buf[0] = '-'
	}
	perms := "rwxrwxrwx"
	for i := 0; i < 9; i++ {
		if mode&(1<<uint(8-i)) != 0 {
			buf[1+i] = perms[i]
		} else {
			buf[1+i] = '-'
		}
	}
	return string(buf[:])
}

func parseSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if len(s) == 0 {
		return 0, fmt.Errorf("empty size")
	}
	upper := strings.ToUpper(s)
	mul := int64(1)
	switch {
	case strings.HasSuffix(upper, "KB"):
		mul = 1024; s = s[:len(s)-2]
	case strings.HasSuffix(upper, "MB"):
		mul = 1024 * 1024; s = s[:len(s)-2]
	case strings.HasSuffix(upper, "GB"):
		mul = 1024 * 1024 * 1024; s = s[:len(s)-2]
	case strings.HasSuffix(upper, "K"):
		mul = 1024; s = s[:len(s)-1]
	case strings.HasSuffix(upper, "M"):
		mul = 1024 * 1024; s = s[:len(s)-1]
	case strings.HasSuffix(upper, "G"):
		mul = 1024 * 1024 * 1024; s = s[:len(s)-1]
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, err
	}
	if n <= 0 {
		return 0, fmt.Errorf("size must be positive")
	}
	return n * mul, nil
}
