# Test data

`ufsfmt.img.gz` is a disk written by the format 2 code of UFSD's UFSFMT
(`src/ufsfmtf.c` of the ufsd repository, commit 9d03ffa), compiled on the host
with `-fexec-charset=IBM1047` so that names and file content are EBCDIC as on
MVS (line ends set to 0x15, as cc370 writes them): 1280 records of 4096 bytes, 1024-byte fragments, cylinder groups of 2 MB
(three groups, two cylinders each, the last one short), owner uid 0 and gid 0,
time stamp 1700000000, with `/etc/passwd` and `/etc/group`.

UFSFMT writes the older form of the UFS1 superblock: `FS_FLAGS_UPDATED` is
clear and `fs_sblockloc` and the 64-bit fields are zero. The image is kept so
that this form is tested as the formatter writes it, not as this tool would
imitate it.
