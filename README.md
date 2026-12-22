# ufsd-utils

Host-side tools for UFSD disk images.

Create, inspect, and manipulate the filesystem images used by the
[UFSD](https://github.com/mvslovers/ufsd) filesystem server on MVS 3.8j
(Hercules). Two disk formats are supported:

- **Format 2** (the default since 2.0.0): the 4.4BSD fast file system in its
  UFS1 form, big-endian. Names up to 255 characters, numeric owners, fragments.
  NetBSD's `makefs` writes it and `fsck_ffs` checks it.
- **Format 1**: the UFS370 layout of UFSD 1.x.

The commands find out the format of an image themselves.

**UFSD 1.x mounts format 1 only.** `create` writes format 2 unless you give
`--format 1`, so write `--format 1` for an image that UFSD 1.x has to mount.
UFSD 2.0.0 and later mount format 2. UFSD before 1.7.0 also reads format 1
only up to the single indirect blocks and 16 directory blocks. The
[User's Guide](docs/user-guide.md) explains how to choose.

## Documentation

The [User's Guide](docs/user-guide.md) is organised by task: create an image,
look at it, fill it, change it, convert a format 1 image to format 2, upload it
to MVS. It has the limits of both formats and the messages you may see.

## Install

```bash
go install github.com/mvslovers/ufsd-utils/cmd/ufsd-utils@latest
```

Or build from source:
```bash
git clone https://github.com/mvslovers/ufsd-utils.git
cd ufsd-utils
go build -o ufsd-utils ./cmd/ufsd-utils
```

## Usage

```bash
# Create a new 10MB disk image (format 2)
ufsd-utils create httpd-web.img --size 10M

# The old format, for UFSD 1.x
ufsd-utils create httpd-web-1.img --size 10M --format 1

# Show image metadata
ufsd-utils info httpd-web.img

# List root directory
ufsd-utils ls httpd-web.img /
ufsd-utils ls -l httpd-web.img /

ufsd-utils cp  ./webroot/index.html httpd-web.img:/index.html
ufsd-utils cp  -r ./webroot/css/    httpd-web.img:/css/
ufsd-utils cat httpd-web.img:/index.html
ufsd-utils mkdir httpd-web.img:/newdir
ufsd-utils rm  httpd-web.img:/oldfile.txt
ufsd-utils mv  httpd-web.img:/old.html httpd-web.img:/new.html
ufsd-utils ln -s index.html httpd-web.img:/default.html

# Copy a format 1 image into a new format 2 image
ufsd-utils convert --passwd passwd --group group old.img new.img
```

`convert` keeps every name, file, symbolic link and hard link. Format 1 names
the owner of a file, format 2 numbers it, so the names are looked up in a
`passwd` file (user names) and a `group` file (group names); `--nobody` maps
names that are in neither to 65534. A file without an owner becomes owned by
root. Times are converted; one after January 2038 does not fit and becomes the
last second of 2038. The old image is not changed and the new one must not
exist. `convert` does not write `/etc/passwd` or `/etc/group` into the new
image; the two files only number the owners. See the
[User's Guide](docs/user-guide.md#convert-a-format-1-image-to-format-2).

## Disk Format

**Format 2** is UFS1 as NetBSD's `sys/ufs/ffs/fs.h` defines it, stored
big-endian: 4096-byte blocks and 1024-byte fragments by default, cylinder
groups of 16 MB, directory entries with names of up to 255 bytes (EBCDIC, as
UFSD stores them), 128-byte inodes with numeric uid and gid and a 64-bit
size, short symbolic links in the inode. See `doc/testing.md` for how it is
checked.

**Format 1** is a Unix V7-style filesystem adapted for MVS 3.8j; the
specification is in [doc/ufsdisk-spec.md](doc/ufsdisk-spec.md). The ufsd
repository keeps a newer text,
[internals/ufsdisk-spec.md](https://github.com/mvslovers/ufsd/blob/main/internals/ufsdisk-spec.md)
(version 1.2), with notes on what UFSD itself reads and writes:

- Block sizes: 512, 1024, 2048, 4096 or 8192 bytes (default 4096); any other value is refused, because UFSD does not mount it
- 128-byte inodes with EBCDIC strings and dual-format timestamps
- 64-byte directory entries (59-char filenames)
- V7-style free block chain
- Big-endian byte order (S/370 native)

## Project Structure

```
cmd/ufsd-utils/     CLI entry point
pkg/ufs/            Format 1 and format 2 library (reusable)
pkg/ebcdic/         EBCDIC ↔ ASCII conversion
docs/               User's Guide
doc/                Format 1 specification, how the tests are run
```

## Related Projects

- [ufsd](https://github.com/mvslovers/ufsd) — Cross-AS filesystem server (MVS 3.8j)
- [ufs370](https://github.com/mvslovers/ufs370) — Original UFS370 library (MVS)
- [ufs370-tools](https://github.com/mvslovers/ufs370-tools) — MVS-side FORMAT tool

## License

MIT
