# ufsd-utils User's Guide

ufsd-utils is a command-line program that creates, fills, inspects and
converts the disk images of [UFSD](https://github.com/mvslovers/ufsd) on your
workstation. An image is a plain file. You build it on the host, then upload
it to MVS as a sequential data set.

This guide is organised by task. Every session shown below is real output of
the program.

- [Which format to use](#which-format-to-use)
- [Install ufsd-utils](#install-ufsd-utils)
- [Create an image](#create-an-image)
- [Look at an image](#look-at-an-image)
- [Put a directory tree into an image](#put-a-directory-tree-into-an-image)
- [Read files back](#read-files-back)
- [Rename, move, link and remove](#rename-move-link-and-remove)
- [Convert a format 1 image to format 2](#convert-a-format-1-image-to-format-2)
- [Upload an image to MVS](#upload-an-image-to-mvs)
- [Limits](#limits)
- [Messages you may see](#messages-you-may-see)
- [Command summary](#command-summary)

## Which format to use

An image has one of two formats. Every command finds out the format of an
image by itself; only `create` needs to be told.

| | Format 1 | Format 2 |
|---|---|---|
| Layout | UFS370, a Unix V7-style file system | UFS1 of the 4.4BSD fast file system, big-endian |
| `create` writes it | with `--format 1` | by default |
| Block size | 512, 1024, 2048, 4096 or 8192 bytes | 4096 or 8192 bytes, with fragments of 512 bytes up to the block size |
| Name length | 59 characters | 255 bytes |
| Owner and group | names (up to 8 characters) | numbers (uid, gid) |
| Times | seconds and microseconds, or milliseconds | seconds and nanoseconds, 32 bits |

> **UFSD 1.x mounts format 1 only.** UFSD 1.x checks the boot block of a data
> set for the format 1 signature and refuses anything else with `UFSD044E ddname: NOT A
> VALID UFS DISK (TYPE=xxxx)`. An image made with the default `create` is a format 2
> image, so UFSD 1.x cannot mount it. For UFSD 1.x write `create --format 1`.
> UFSD 2.0.0 and later mount format 2.

> **UFSD before 2.0.0 reads less than ufsd-utils writes in format 1.**
> ufsd-utils uses all of the format: double and triple indirect blocks, and
> directories of more than 16 blocks. UFSD before 2.0.0 follows only the direct
> and the single indirect blocks. It cuts a file after about 4 MB (4096-byte
> blocks) and does not read a directory past 16 blocks (1024 entries at 4096
> bytes). Keep files and directories of a format 1 image for such a UFSD below
> these sizes. UFSD 2.0.0 also follows double and triple indirect blocks.

### Disks formatted on MVS

ufsd-utils reads and writes both the format 2 images that `create` makes and
the format 2 disks that were formatted on MVS. A disk that UFSFMT of UFSD 2.0
formatted, also one that UFSMIGR filled afterwards, needs ufsd-utils 2.0.1 or
later. ufsd-utils 2.0.0 refuses it with `superblock location 0 is not the
standard one`.

To work on such a disk, copy the data set to your workstation in binary,
without any conversion. UFSD holds a data set that it has mounted read/write,
so unmount the disk first. UFSFMT writes an older form of the superblock than
`create` does. When ufsd-utils writes to the disk, it keeps that form. To send
the disk back, see [Upload an image to MVS](#upload-an-image-to-mvs).

## Install ufsd-utils

You need Go 1.22 or later. Either install the program:

```
go install github.com/mvslovers/ufsd-utils/v2/cmd/ufsd-utils@latest
```

or build it from source:

```
git clone https://github.com/mvslovers/ufsd-utils.git
cd ufsd-utils
go build -o ufsd-utils ./cmd/ufsd-utils
```

Every release also carries `ufsd-utils-<os>-<arch>.tar.gz` for macOS and Linux
(amd64 and arm64). `ufsd-utils version` prints the version, and `ufsd-utils
help` lists the commands.

## Create an image

An image is created and formatted in one step. `--size` takes a number of
bytes or a number with `K`, `M` or `G` (`10M`, `1G`; `KB`, `MB` and `GB` are
accepted too). The default is 10M. If `create` fails, it leaves no file behind.

### Format 2 (the default)

```
$ ufsd-utils create t2.img --size 20M
Creating t2.img (20M, format 2, blksize=4096)
  Volume size:     5120 blocks (20.00 MB)
  Block size:      4096 bytes, fragment size 1024 bytes
  Cylinder groups: 2 of 4096 blocks, 2048 inodes each
  Free:            4981 blocks, 2 fragments, 4093 inodes
  Root owner:      uid 0, gid 0
  Format:          UFS1 (format 2), big-endian

  Upload to MVS:  ufsd-utils upload t2.img --dsn YOUR.DATASET.NAME
Done.
```

The file system is divided into cylinder groups of 16 MB. Each group has its
own inodes. The options of format 2 are:

| Option | Default | Meaning |
|---|---|---|
| `--blksize N` | 4096 | Block size, 4096 or 8192. `--blocksize` is a synonym. |
| `--fragsize N` | 1024 | Fragment size, a power of two from 512 up to the block size, at most 8 fragments to a block. With 4096-byte blocks the smallest is 512, with 8192-byte blocks it is 1024 (block size / 8). |
| `--bytes-per-inode N` | 8192 | One inode for this many bytes. A smaller number gives more inodes. |
| `--cg-size N` | 16M | Size of a cylinder group. At least twice the block size, at most 1G. |
| `--uid N`, `--gid N` | 0, 0 | Owner and group of the root directory. |

A file or directory made later takes the owner and group of the directory it
is made in. A new image has a reserved free space of 5 percent, which
`info` shows. ufsd-utils does not enforce it.

```
$ ufsd-utils create t.img --size 64M --uid 1001 --gid 200 --fragsize 512 --bytes-per-inode 4096 --cg-size 8M
Creating t.img (64M, format 2, blksize=4096)
  Volume size:     16384 blocks (64.00 MB)
  Block size:      4096 bytes, fragment size 512 bytes
  Cylinder groups: 8 of 2048 blocks, 2048 inodes each
  Free:            15843 blocks, 6 fragments, 16381 inodes
  Root owner:      uid 1001, gid 200
  Format:          UFS1 (format 2), big-endian
```

### Format 1

```
$ ufsd-utils create old.img --format 1 --size 10M --owner IBMUSER --group STAFF
Creating old.img (10M, format 1, blksize=4096, inodes=10.0%)
  Volume size:     2560 blocks (10.00 MB)
  Block size:      4096 bytes
  Inode blocks:    8 (256 inodes)
  Data blocks:     2550 (free: 2549)
  Root owner:      IBMUSER/STAFF
  Format:          UFS370 v1 (time64 timestamps)
```

| Option | Default | Meaning |
|---|---|---|
| `--blksize N` | 4096 | Block size: 512, 1024, 2048, 4096 or 8192. Any other value is refused, because UFSD does not mount it. |
| `--inodes P` | 10 | Percent of the blocks that hold inodes, 1 to 50. A value outside this range is refused. |
| `--owner NAME`, `--group NAME` | none | Owner and group of the root directory. Without them the root directory has no owner (`info` prints `(none)`). |

A file or directory made later takes the owner and group of the directory it
is made in.

A format 1 image stores an owner or group name in 8 characters. A longer name
is cut to 8 characters without a message: `create` prints the name you gave,
`info` shows the stored one.

```
$ ufsd-utils create c.img --format 1 --size 8M --owner TOOLONGNAME1 --group STAFFGROUP12
  ...
  Root owner:      TOOLONGNAME1/STAFFGROUP12
$ ufsd-utils info c.img
  ...
Root owner:      TOOLONGN
```

> **A defect** (ufsd-utils#29): `--inodes 0` is accepted. The first line prints
> `inodes=0.0%`, but the image gets the default 10 percent.

### Options of the other format

An option that belongs to the other format is refused:

```
$ ufsd-utils create t3.img --owner X
error: --owner belongs to format 1; format 2 stores numbers (--uid, --gid) and sizes its inodes with --bytes-per-inode
$ ufsd-utils create t4.img --format 1 --uid 3
error: --uid belongs to format 2
$ ufsd-utils create t5.img --blksize 2048
Creating t5.img (10M, format 2, blksize=2048)
error: invalid block size 2048 for format 2 (must be 4096 or 8192)
```

## Look at an image

`info` prints the metadata of an image of either format. For format 2 it shows
the cylinder groups, the free blocks and fragments and the root directory:

```
$ ufsd-utils info t2.img
Image:           t2.img
Format:          2 (UFS1, big-endian)
Block size:      4096 bytes, fragment size 1024 bytes
Written:         2026-12-22 13:40:59 UTC

Volume size:     5120 blocks (20.00 MB)
Cylinder groups: 2 of 4096 blocks (16.00 MB)
Data space:      19927 fragments, 19926 free (0.0% used)
Free:            4981 blocks, 2 single fragments
Inodes:          4096 total, 3 used, 4093 free (0.1% used)
Directories:     1
Reserved:        5% (not enforced by this tool)

Root inode:      2
Root owner:      uid 0, gid 0
Root mode:       0755
Root nlink:      2
Root size:       512 bytes
Root mtime:      2026-12-22 13:40:59 UTC

  Upload to MVS:  ufsd-utils upload t2.img --dsn YOUR.DATASET.NAME
```

For format 1 it shows the block counts, the inode blocks and the owner and
group of the root directory:

```
$ ufsd-utils info old.img
Image:           old.img
Format:          1 (UFS370 v1)
Block size:      4096 bytes
Boot type:       2 (check: 0xFFFD)
Created:         2026-12-22 13:37:07 UTC
Updated:         2026-12-22 13:37:07 UTC

Volume size:     2560 blocks (10.00 MB)
Data blocks:     2550 total, 1 used, 2549 free (0.0% used)
Inodes:          256 total, 2 used, 254 free (0.8% used)
Inode blocks:    8 (sector 2..9)
Data start:      sector 10

Root inode:      2
Root owner:      IBMUSER
Root group:      STAFF
Root mode:       0755
Root nlink:      2
Root size:       128 bytes
Root mtime:      2026-12-22 13:37:07 UTC

  Upload to MVS:  ufsd-utils upload old.img --dsn YOUR.DATASET.NAME
```

`ls` lists a directory, `ls -l` lists it in the long form: mode, link count,
owner, group, size, modification time and name. All times are UTC. The
entries come in directory order, not sorted. `.` and `..` are listed. A
symbolic link shows its target after `->`.

An image path is `image` (the root directory), `image:/` or `image:/path`.
In a format 1 image the owner and group are names; in a format 2 image they
are numbers.

```
$ ufsd-utils ls -l old.img
drwxr-xr-x   4 IBMUSER  STAFF           128 2026 Dec 22 13:37 .
drwxr-xr-x   4 IBMUSER  STAFF           128 2026 Dec 22 13:37 ..
drwxr-xr-x   2 IBMUSER  STAFF           128 2026 Dec 22 13:37 css
drwxr-xr-x   2 IBMUSER  STAFF           128 2026 Dec 22 13:37 img
-rwxr-xr-x   1 IBMUSER  STAFF            32 2026 Dec 22 13:37 index.html
lrwxrwxrwx   1 IBMUSER  STAFF            10 2026 Dec 22 13:37 default.html -> index.html
```

## Put a directory tree into an image

`mkdir` makes a directory; `-p` makes the parents as needed. `cp` copies a
file from the host into the image, and `cp -r` copies a directory. `cp -r`
copies the *contents* of the host directory into the target directory, and
makes the target if it does not exist.

```
$ ufsd-utils mkdir -p s.img:/web/css
  created /web/css
$ ufsd-utils cp -r site s.img:/web
  mkdir /web/css
    site.css -> /web/css/site.css (19 bytes, txt)
  mkdir /web/img
    logo.bin -> /web/img/logo.bin (5000 bytes, bin)
  index.html -> /web/index.html (32 bytes, txt)
```

The program names the mode it used for every file: `txt` or `bin`.

**Text and binary.** In text mode `cp` converts the file from ASCII to EBCDIC
(IBM-1047, with a line feed becoming the new-line character `0x15`) on the way
in, and back on the way out. Without an option the mode follows the file name
extension: `.html .htm .txt .css .js .xml .json .csv .sh .c .h .s .md .cfg
.conf .toml .yaml .yml .ini .log .jcl .proc` are text, everything else is
binary. `-t` forces text and `-b` forces binary:

```
$ ufsd-utils cp -b site/index.html s.img:/web/raw.html
  site/index.html -> s.img:/web/raw.html (32 bytes)
```

The names of files and directories are converted the same way, so a name is
stored in EBCDIC and shown in ASCII.

`cp` does not overwrite. Copying a file whose name exists in the target
directory fails:

```
$ ufsd-utils cp site/index.html s.img:/web/index.html
error: create /web/index.html: "index.html" already exists in "/web"
```

Remove the old file first (see below). `cp` reads a whole file into memory,
and it copies between the host and one image, never between two images.

A file made by `cp` has the mode 0644 in format 2 and 0755 in format 1. A
file or directory takes the owner and group of the directory it is made in.

A name that is too long for the format is refused:

```
$ ufsd-utils cp short.txt old.img:/nnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnn.txt
error: create /nnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnn.txt: name too long: "nnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnnn.txt" (104 > 59)
```

## Read files back

`cat` prints a file of the image on the standard output, converted from EBCDIC
to ASCII. `cat -b` prints it unchanged. `cp` in the other direction copies a
file out of the image.

```
$ ufsd-utils cat old.img:/index.html
<html><body>Hello</body></html>
$ ufsd-utils cp s.img:/web/img/logo.bin ./out.bin
  s.img:/web/img/logo.bin -> ./out.bin (5000 bytes)
```

`cat` always converts unless you give `-b`. `cp` converts by the extension of
the file, as above.

`cat` and `cp` do not follow a symbolic link. Naming a link gives an error:

```
$ ufsd-utils cat s.img:/web/home.html
error: read /web/home.html: inode 9 is not a regular file
```

Read the target the link names instead. `ls -l` shows it.

## Rename, move, link and remove

`mv` renames or moves a file or directory within one image. If the target is
an existing directory, the source is moved into it:

```
$ ufsd-utils mv old.img:/default.html old.img:/home.html
  /default.html -> /home.html
$ ufsd-utils mv old.img:/css old.img:/img
  /css -> /img/css
```

An existing file is replaced. An existing directory is replaced only if it is
empty, and a directory is never replaced by a file or a file by a directory.
A directory cannot be moved below itself. Both paths must be in the same
image. A directory that moves to a new parent keeps its contents; its `..`
entry and the link counts of both parents are updated.

`ln -s TARGET image:/LINK` makes a symbolic link. The target is stored as
you give it, converted to EBCDIC; it need not exist. A target is 1 to 253
bytes long. UFSD resolves a relative target against the directory that holds
the link.

```
$ ufsd-utils ln -s index.html s.img:/web/default.html
  /web/default.html -> index.html
```

Only symbolic links exist: `ln` without `-s` prints its usage and stops.

`rm` removes a file or a link; `rm -r` removes a directory and everything in
it; `rmdir` removes an empty directory. The blocks and inodes return to the
free pool.

```
$ ufsd-utils rm s.img:/web
error: "/web" is a directory (use rm -r)
$ ufsd-utils rmdir s.img:/web/css
error: "/web/css": directory is not empty
$ ufsd-utils rm -r s.img:/web/img
  removed /web/img
```

The two formats word the refusal of `rmdir` differently. A format 2 image says
`error: "/web/css": directory is not empty`, as above. A format 1 image says
`error: directory "/web/css" is not empty`.

## Convert a format 1 image to format 2

You have a format 1 image, made earlier by UFSD or by ufsd-utils, and want it
as a format 2 image. `convert` reads the old image and writes a new one:

```
ufsd-utils convert [--passwd FILE] [--group FILE] [--nobody] [--size N]
                   [--blksize N] [--fragsize N] [--bytes-per-inode N]
                   [--cg-size N] OLD NEW
```

The old image is opened read-only and is not changed. The new image must not
exist. If the conversion fails, no new image is left behind.

### What is kept

- The tree: every directory, file, symbolic link and hard link. A hard link
  stays a hard link (one inode with a link count of 2).
- Every name, byte for byte as stored. No name is decoded and encoded again.
- The content of every file, including files with double or triple indirect
  blocks and files with holes. A symbolic link keeps its target as stored.
- The permissions and the code page of every inode.
- The times, with the limit below.

### Owners: the passwd and group files

Format 1 names the owner and the group of a file; format 2 numbers them. You
tell `convert` the numbers in two files in the usual Unix form:

```
# name:x:uid:gid:comment:home:shell
root:x:0:0:root:/:/bin/sh
ibmuser:x:1001:200:Mike:/u/ibmuser:/bin/sh
```

in `passwd`, and in `group`:

```
root:x:0:
staff:x:200:ibmuser
```

- An owner name is looked up in the passwd file. The match ignores case, as
  UFSD matches an MVS user id. The same holds for a group name in the group
  file and for the user name that stands in for a group. If a name occurs twice, the first line counts.
- A group name is looked up in the group file. If it is not there, it is looked
  up as a *user* name in the passwd file and takes that user's gid.
- A file with no owner, or no group, becomes owned by root (uid 0, gid 0).
  That is what `create --format 1` without `--owner` makes.
- Blank lines and lines that start with `#` are skipped. A line that is not
  valid makes the command fail and names its line number.
- A name that no file knows makes the conversion fail. The command names
  every such name and writes nothing:

```
$ ufsd-utils convert old.img new.img
Converting old.img to new.img
error: no uid or gid for group STAFF, owner IBMUSER; add them to the passwd and group files, or map them to nobody (65534)
```

With both files the conversion goes through:

```
$ ufsd-utils convert --passwd passwd --group group old.img new.img
Converting old.img to new.img
  Directories:     2
  Files:           3 (5051 bytes)
  Symbolic links:  1
  Hard links:      0
  New image:       10.00 MB, 1 cylinder groups, 1280 inodes (1271 free)

  Upload to MVS:  ufsd-utils upload new.img --dsn YOUR.DATASET.NAME
Done.
$ ufsd-utils ls -l new.img
drwxr-xr-x   3 1001     200             512 2026 Dec 22 13:37 .
drwxr-xr-x   3 1001     200             512 2026 Dec 22 13:37 ..
drwxr-xr-x   3 1001     200             512 2026 Dec 22 13:37 img
-rwxr-xr-x   1 1001     200              32 2026 Dec 22 13:37 index.html
lrwxrwxrwx   1 1001     200              10 2026 Dec 22 13:37 home.html -> index.html
```

### `--nobody`

If you do not care who owns the files, or some names are not in your files,
`--nobody` maps every name that no file knows to uid 65534 and gid 65534. The
result lists the names that went there:

```
$ ufsd-utils convert --nobody old.img nb.img
Converting old.img to nb.img
  Directories:     2
  Files:           3 (5051 bytes)
  Symbolic links:  1
  Hard links:      0
  New image:       10.00 MB, 1 cylinder groups, 1280 inodes (1271 free)
  Mapped to nobody (65534): group STAFF, owner IBMUSER

  Upload to MVS:  ufsd-utils upload nb.img --dsn YOUR.DATASET.NAME
Done.
```

`--nobody` and a passwd file work together: the names in the file get their
numbers, the others go to 65534.

```
$ ufsd-utils convert --nobody --passwd passwd old.img nb2.img
...
  Mapped to nobody (65534): group STAFF
$ ufsd-utils ls -l nb2.img
drwxr-xr-x   3 1001     65534           512 2026 Dec 22 13:37 .
```

### Times and the year 2038

Format 1 keeps a time as seconds and microseconds, or as milliseconds.
Format 2 keeps seconds and nanoseconds, and the seconds are a signed 32-bit
number. The last second it holds is 19 January 2038, 03:14:07 UTC. A time
after that does not fit. `convert` sets it to that last second and says how
many times it changed (the number is N in the line):

```
  Warning: N times after January 2038 became 2038-01-19 03:14:07 UTC
```

The count is of times, not of files: an inode has an access, a modification
and a change time.

A time that is missing in the old image (all zero) becomes 0, 1 January 1970.
The limit belongs to format 2: no inode of a format 2 image carries a time
after January 2038.

### Size and inodes

The new image is as large as the old one unless `--size` gives another size.
The block size is 4096 unless `--blksize` says 8192. `--fragsize`,
`--bytes-per-inode` and `--cg-size` are those of `create`.

Without `--bytes-per-inode`, `convert` takes 8192 bytes per inode if that
leaves room for the inodes of the old image, and fewer bytes per inode (more
inodes) if it does not. If the new image cannot hold the old tree, the command
stops and removes it:

```
$ ufsd-utils convert --size 2M big1.img big2.img
Converting big1.img to big2.img
error: /big.bin: no space left on image: the source holds 2 inodes and 3000000 bytes of file data; use a larger --size
```

The message names the number of inodes of the old image and the bytes of file
data in it. Give `--size` more than that, and room for the directories and the
inodes.

### What `convert` does not do

- It does not write `/etc/passwd` or `/etc/group` into the new image. The two
  files are used to number the owners and are not copied. If your system
  needs them in the root file system, you add them yourself with `cp`.
- It does not change the old image and does not convert it in place.
- It does not read a format 2 image. `convert` of a format 2 image fails with
  `error: web.img is a format 2 (UFS1) image; convert reads format 1`.
- It does not convert an object that is neither a directory, a file nor a
  symbolic link. UFSD does not make such objects; if the old image has one,
  `convert` skips it and prints `warning: not converted:` and its path.
- It does not upload the result. See the next task.

## Upload an image to MVS

`upload` sends an image to MVS as a sequential data set, through the mvsMF
REST API of the target system. It works for both formats; it takes the block
size from the image and the number of blocks from the size of the file.

```
ufsd-utils upload [--host H] [--port P] [--replace] --dsn DSN image
```

The connection comes from environment variables, or from a file named `.env`
in the current directory (a variable already set in the environment wins):

| Variable | Meaning |
|---|---|
| `MVS_HOST` | Host of the mvsMF server. Required (or `--host`). |
| `MVS_PORT` | Port, default 1080 (or `--port`). |
| `MVS_USER`, `MVS_PASS` | User id and password. Required. |

`upload` allocates the data set (`DSORG=PS`, `RECFM=U`, `LRECL` and `BLKSIZE`
equal to the block size of the image, primary space in tracks computed for a
3350 and no secondary space), then sends the image as binary. It stops if the
data set exists. With `--replace` it deletes the old data set and allocates a
new one.

UFSD 1.x cannot mount a format 2 image (see [Which format to
use](#which-format-to-use)). How UFSD mounts a data set is described in the
UFSD documentation.

## Limits

| | Format 1 | Format 2 |
|---|---|---|
| Name | 59 characters | 255 bytes |
| Symbolic link target | 1 to 253 bytes | 1 to 253 bytes |
| File size | 4 GiB - 1 | no limit but the size of the image |
| Smallest image | 8 blocks; `create` says if it needs more | 8 blocks; `create` says if it needs more |
| Largest image | not checked by ufsd-utils | fewer than 2^31 fragments (just under 2 TB with 1024-byte fragments); `create` refuses more |
| Owner and group | names of up to 8 characters; a longer name is cut without a message | 32-bit numbers |
| Time | no limit at 2038 | until 19 January 2038, 03:14:07 UTC |

Both formats use direct, single, double and triple indirect blocks. UFSD before
2.0.0 reads format 1 only up to the single indirect blocks (see [Which format to
use](#which-format-to-use)).

## Messages you may see

Every error starts with `error:` and ends the command with the exit code 1.

| Message | Meaning |
|---|---|
| `... already exists` | `cp`, `mkdir`, `ln -s` and `convert` do not overwrite. Remove the old object. |
| `invalid inode percentage 90 (must be between 1 and 50)` | `--inodes` of format 1 is outside 1 to 50. |
| `name too long: ... (104 > 59)` | A format 1 name is at most 59 characters. |
| `... is a directory (use rm -r)` | `rm` needs `-r` for a directory. |
| `"/d": directory is not empty` (format 2), `directory "/d" is not empty` (format 1) | `rmdir` removes only an empty directory. |
| `... belongs to format 1` / `... belongs to format 2` | An option of `create` that the chosen format does not know. |
| `invalid block size 2048 for format 2 (must be 4096 or 8192)` | Format 2 blocks are 4096 or 8192 bytes. |
| `invalid fragment size 512 for block size 8192 (a power of two from 1024 to 8192)` | The fragment is a power of two from 512 up to the block size, with at most 8 to a block. |
| `no uid or gid for ... ` | `convert` found names that neither file knows. Add them or use `--nobody`. |
| `... is a format 2 (UFS1) image; convert reads format 1` | `convert` only reads format 1. |
| `no space left on image ...` | The image is full. For `convert`, give `--size`. |
| `an image of N bytes cannot hold the M inodes of the source; use a larger --size` | `convert` cannot plan enough inodes for the old tree in an image of the given size. Give `--size` more. |
| `... is not a UFS image` | The file is neither a format 1 nor a format 2 image. |
| `superblock location 0 is not the standard one` | You run ufsd-utils 2.0.0 on a disk that was formatted on MVS. Use 2.0.1 or later. |
| `superblock location N is not the standard one` | From 2.0.1: the superblock names a location other than 0 or 8192. ufsd-utils does not open such a disk. |
| `... is a little-endian UFS1 image` | The image was made for a little-endian machine. ufsd-utils reads big-endian UFS1 only. |
| `cannot move between two images` | `mv` works inside one image. |
| `inode N is not a regular file` | `cat` or `cp` named a symbolic link or a directory. |

## Command summary

| Command | Purpose |
|---|---|
| `create [--format 1\|2] [--size N] [...] IMAGE` | Create and format an image (format 2 by default). |
| `info IMAGE` | Show the metadata of an image. |
| `ls [-l] IMAGE[:/PATH]` | List a directory. |
| `cp [-r] [-t\|-b] SRC DST` | Copy between the host and an image. |
| `cat [-b] IMAGE:/PATH` | Print a file of the image. |
| `mkdir [-p] IMAGE:/PATH` | Make a directory. |
| `rm [-r] IMAGE:/PATH` | Remove a file, a link, or with `-r` a directory tree. |
| `rmdir IMAGE:/PATH` | Remove an empty directory. |
| `mv IMAGE:/SRC IMAGE:/DST` | Rename or move inside one image. |
| `ln -s TARGET IMAGE:/LINK` | Make a symbolic link. |
| `convert [options] OLD NEW` | Copy a format 1 image into a new format 2 image. |
| `upload --dsn DSN IMAGE` | Send an image to MVS. |
| `version`, `help` | Show the version or the usage. |
