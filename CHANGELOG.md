# Changelog

## 2.0.1

### Fixed

- Disks formatted on MVS with UFSFMT of UFSD 2.0, including disks filled by
  UFSMIGR, now open. Every command stopped with `superblock location 0 is not
  the standard one`. UFSFMT writes the older form of the UFS1 superblock,
  without `FS_FLAGS_UPDATED` and with size, data size, summary address, time
  and totals in the 32-bit fields only. ufsd-utils reads that form and, when
  it writes to such a disk, keeps it. A superblock location other than 0 or
  8192 is still refused. (#43)
