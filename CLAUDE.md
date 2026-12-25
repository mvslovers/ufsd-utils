# ufsd-utils — Host-Side Tools for UFSD Disk Images

Create, inspect, and manipulate UFSD filesystem images (format 1, UFS370, and
format 2, UFS1) on macOS/Linux
without access to the mainframe. Intended as the standard tool for
off-host image provisioning — the alternative to MVS batch FORMAT jobs.

## Current Status

**Early development.** Core functionality works (create, info, ls, cp, cat,
mkdir, rm, rmdir, mv, ln -s) on both formats, and `convert` (format 1 into a new
format 2 image). Files and directories
use direct, single, double and triple indirect blocks.

- **Format 1**: the V7-style layout of UFSD 1.x (`doc/ufsdisk-spec.md`).
- **Format 2** (from 2.0.0): the 4.4BSD fast file system in its UFS1 form,
  big-endian, that NetBSD's `makefs` writes and `fsck_ffs` checks. `create`
  writes it by default; `--format 1` keeps the old one.

## Architecture

Single Go binary (`cmd/ufsd-utils/main.go`) with two reusable packages:

| Package | Purpose |
|---------|---------|
| `pkg/ufs/` | UFS370 on-disk format library (read/write images) |
| `pkg/ebcdic/` | EBCDIC IBM-1047 (default) / CP037 ↔ ASCII conversion |

The `pkg/ufs/` library is designed for reuse — keep it clean and independent
of CLI concerns.

### Key Files

| File | Purpose |
|------|---------|
| `cmd/ufsd-utils/main.go` | CLI entry point, all subcommands |
| `pkg/ufs/fs.go` | `FS` interface, format detection, `OpenFS`, `CreateImage` |
| `pkg/ufs/types.go` | Format 1 constants, on-disk structures (boot, superblock, inode, dirent) |
| `pkg/ufs/image.go` | Format 1: image create/open, sector I/O, inode/directory read |
| `pkg/ufs/write.go` | Format 1: file/directory creation, path resolution, directory entries, rename |
| `pkg/ufs/bmap.go` | Format 1: block mapping through the indirect blocks |
| `pkg/ufs/alloc.go` | Format 1: block/inode allocation, free chain management |
| `pkg/ufs/timev.go` | Dual-format timestamp (V1 sec+usec / V2 time64) |
| `pkg/ufs/convert.go` | `convert`: a format 1 image into a new format 2 image (names unchanged, owners through passwd/group files, times, hard links, symbolic links) |
| `pkg/ufs/ffs*.go` | Format 2: superblock and cylinder groups (`ffs.go`, `ffscg.go`), allocation, inodes, block mapping, directories, operations, mkfs |
| `pkg/ebcdic/ebcdic.go` | IBM-1047 and CP037 translation tables and conversion functions |
| `doc/ufsdisk-spec.md` | **Authoritative** on-disk format specification |

## On-Disk Format

**Format 1**: the format spec is in `doc/ufsdisk-spec.md` — read it before
making structural changes to the format 1 code.

- All multi-byte integers are **big-endian** (S/370 native)
- All strings on disk are **EBCDIC** (IBM-1047 by default; `ebcdic.SetCodepage` selects CP037)
- 128-byte inodes, 64-byte directory entries (59-char filenames)
- Block sizes 512, 1024, 2048, 4096, 8192 (default 4096); powers of two only
- V7-style free block chain in superblock
- Dual-format timestamps (auto-detected by useconds threshold)

**Format 2** is UFS1 as NetBSD's `sys/ufs/ffs/fs.h` defines it, in big-endian
byte order (`makefs -B be -o version=1`). The fields the code uses are read at
their offsets there; `pkg/ufs/ffs.go` lists them. Defaults: 4096-byte blocks,
1024-byte fragments, cylinder groups of 16 MB, one inode per 8192 bytes, one
cylinder per group (what `makefs` writes), no cluster maps (but the cluster
maps of an image that has them are kept up to date).

- The superblock has two forms, told apart by `FS_FLAGS_UPDATED` (offset
  211). `create` and `makefs` set it and use the 64-bit fields. UFSD's UFSFMT
  leaves it clear, has size, data size, summary address, time and totals in the
  32-bit fields only and leaves `fs_sblockloc` 0. Read a field that exists
  twice through `sbField`, and write an image back in the form it has.
- Names are stored as UFSD receives them, in **EBCDIC**, up to 255 bytes,
  `.` and `..` included: UFSD writes them that way and matches them that way
  (it does not find `..` in a path when it is ASCII). `fsck_ffs` insists on
  ASCII, so it is run on a copy with the dots turned (`fsckffs` in
  `pkg/ufs/tools_test.go`). The reader takes either form; images of builds
  before this fix hold ASCII dots, and a write leaves those alone.
- Owner and group are numbers (uid, gid). New inodes take both from the
  parent directory. The format 1 code page of an inode lives in bytes 120 to
  123 of the inode (`di_modrev`), as the UFS1 spike found.
- A symbolic link of fewer than 60 bytes is kept in the inode; a longer one in
  a block. The target is stored as given (EBCDIC).
- Times are seconds and nanoseconds in 32 bits: later than 2038 does not fit.
- Everything a checker computes (free counts, fragment runs, cluster maps) is
  recomputed from the bitmaps when a cylinder group is written. Do not
  maintain it by hand.
- `fsck_ffs -n -f` must call every image the tool writes clean, on a copy with
  the dots turned to ASCII. See `doc/testing.md`.

## Known Limitations

- **No overwrite** — `CreateFile` fails if the name already exists
- **No fsck** — no consistency checker yet (the tests carry their own,
  `fsck1` in `pkg/ufs/check_test.go`)
- A format 1 file is at most 4 GiB - 1 (32-bit size in the inode)

## CLI Commands

```
ufsd-utils create  <image> [--format 1|2] [--size N] [--blksize N]   Create + format image (format 2 by default)
ufsd-utils info    <image>                             Show image metadata
ufsd-utils ls [-l] <image[:/path]>                     List directory
ufsd-utils cp [-r] [-t|-b] <src> <dst>                 Copy host↔image
ufsd-utils cat [-b] <image[:/path]>                    Print file content
ufsd-utils mkdir [-p] <image[:/path]>                  Create directory
ufsd-utils rm   [-r]  <image[:/path]>                  Remove file or directory
ufsd-utils rmdir      <image[:/path]>                  Remove empty directory
ufsd-utils upload     <image> --dsn DSN                Upload image to MVS
```

Image paths accept: `img`, `img:`, `img:/`, `img:/path` — without path
defaults to root (/). For `cp`, the colon is required to distinguish
image paths from host paths.
Text mode (ASCII↔EBCDIC) is auto-detected by file extension.

## Coding Rules

- **Go 1.22+**, standard library only (no external dependencies)
- Format 1 disk I/O goes through `Image.ReadSector` / `Image.WriteSector`; format 2 through `Image2.readAt` / `writeAt`
- Big-endian helpers in `timev.go` (`getU32BE`, `putU32BE`, etc.) —
  use these, not `encoding/binary` directly in new code (except `image.go`
  which uses `binary.BigEndian` as `be` for historical reasons)
- EBCDIC conversion happens at the I/O boundary, not inside `pkg/ufs/`
  — the `ufs` package stores raw EBCDIC bytes in inode Owner/Group fields
- Keep `pkg/ufs/` free of `fmt.Print*` or `os.Exit` — errors bubble up
  to the CLI layer
- Comments and documentation in English

## Testing

Tests use Go's standard `testing` package. Target: high coverage for
`pkg/ufs/` and `pkg/ebcdic/`.

Test approach:
- Unit tests for EBCDIC conversion (`pkg/ebcdic/`)
- Round-trip tests for `pkg/ufs/`: create image → write files → read back → verify
- Every test of behaviour runs for both formats (`eachFormat`) and ends in a
  volume check (`checkFS`); for format 2 that includes `fsck_ffs` when it is
  available
- Table-driven tests where applicable
- Test files go next to the code: `pkg/ufs/image_test.go`, etc.

Run tests:
```
go test ./...
```

## Build & Run

```
go build -o ufsd-utils ./cmd/ufsd-utils
go test ./...
```

No external dependencies. No MVS connectivity required.

## Related Projects

- [ufsd](https://github.com/mvslovers/ufsd) — UFS370 filesystem server (MVS STC)
- [ufs370](https://github.com/mvslovers/ufs370) — Original UFS370 library (MVS, legacy)
- [ufs370-tools](https://github.com/mvslovers/ufs370-tools) — MVS-side FORMAT tool (legacy)
