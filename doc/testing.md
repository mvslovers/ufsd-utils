# Testing

```
go test ./...
```

runs everything that needs nothing but Go. Format 2 is a format other people
wrote and have tools for, so the tests also use them when they are there:

| Tool | Used for |
|---|---|
| `fsck_ffs` | Every image written by ufsd-utils must be called clean (`fsck_ffs -n -f`), run on a copy in which `.` and `..` are turned to ASCII, because the tool writes them in EBCDIC like UFSD and `fsck_ffs` insists on ASCII. A control test checks that it refuses an image with a wrong link count. |
| `makefs` | Images made with `makefs -t ffs -B be -o version=1,...` are read with the same tree and file hashes, and written to and checked again. |
| `icat` (The Sleuth Kit) | An independent reader reads the files of an image written here. |

Tests that need a tool are skipped when it cannot be run, so a plain
`go test ./...` is green on a machine without them. The run that counts for
a change to `pkg/ufs/ffs*.go` has them.

## Where the tools come from

Either on the `PATH`, or in a container image. Name the image in
`UFSD_UTILS_TOOLS_IMAGE` and the tests run each tool through
`docker run` with the image directory mounted:

```
export UFSD_UTILS_TOOLS_IMAGE=ufsd-utils-tools
go test ./...
```

A Dockerfile for such an image (Debian packages `makefs` and `sleuthkit`;
`fsck_ffs` is NetBSD's, built unmodified from its sources with the build
glue that lives in `internals/spike-ufs1/q2-tools/fsck_ffs-linux` of the
[ufsd](https://github.com/mvslovers/ufsd) repository). Put the Dockerfile in an
empty directory, copy that `fsck_ffs-linux` directory next to it as
`fsck_ffs-linux/`, and build:

```
git clone --depth 1 https://github.com/mvslovers/ufsd.git
mkdir tools && cp -r ufsd/internals/spike-ufs1/q2-tools/fsck_ffs-linux tools/
# write the Dockerfile below to tools/Dockerfile
docker build -t ufsd-utils-tools tools
```


```
FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
    makefs sleuthkit gcc libc6-dev libbsd-dev git ca-certificates make \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /build
RUN git clone --filter=blob:none --sparse --depth 1 https://github.com/NetBSD/src.git netbsd \
    && cd netbsd && git sparse-checkout set sbin/fsck_ffs sbin/fsck sbin/dump \
       sys/ufs sys/kern sys/sys lib/libprop lib/libutil
COPY fsck_ffs-linux /build/fsck_ffs-linux
RUN mkdir -p /build/out && sh /build/fsck_ffs-linux/build.sh /build/netbsd /build/out \
    && install /build/out/fsck_ffs /usr/local/bin/fsck_ffs
```

## What the tests cover

- `pkg/ufs/fs_test.go`: the same suite for both formats through the `FS`
  interface: file sizes up to the double indirect range, trees, remove, symbolic
  links, large directories, rename, link counts, a full image.
- `pkg/ufs/check_test.go`, `check2_test.go`: volume checks of our own (every
  block is in exactly one place, counters agree), so a run without the BSD
  tools still finds a leaked or doubly used block.
- `pkg/ufs/ffs_test.go`, `makefs_test.go`, `tools_test.go`: format 2 layouts,
  refusals, names, and the tests against the BSD tools.
- `pkg/ufs/convert_test.go`: `convert` of format 1 images with files in every
  indirect range, a hole, symbolic links, a hard link, owners, times and code
  pages: every name byte for byte, every file, every owner mapped, every time
  converted, the copy checked by `fsck_ffs` and written to.
- `cmd/ufsd-utils/main_test.go`: the command line.
