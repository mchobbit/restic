//go:build linux

// Package fsalloc holds BackOtter's rule (S5) for which files fallocate(2)
// allocates, for internal/fileio's PreallocateFile and internal/fs's
// FillHoles.
package fsalloc

import "golang.org/x/sys/unix"

// bcachefsSuperMagic is BCACHEFS_SUPER_MAGIC, statfs(2)'s f_type on bcachefs
// (internal/fs has its own copy).
const bcachefsSuperMagic = 0xca451a4e

// btrfsSuperMagic is BTRFS_SUPER_MAGIC, statfs(2)'s f_type on btrfs.
const btrfsSuperMagic = 0x9123683e

// fsNocowFl is FS_NOCOW_FL, btrfs's no-copy-on-write file flag (C).
const fsNocowFl = 0x00800000

// Allocates tells whether fallocate(2) is to allocate the file open as fd
// (preallocate it, or fill its holes), by BackOtter's rule S5: not on btrfs
// but for a no-copy-on-write file (FS_NOCOW_FL, a swap file), and never on
// bcachefs.  Neither compresses what fallocate(2) allocated, so a restore
// onto a compressing mount (compress=zstd) would need every file's full
// size, and might not fit where the source did.  A NOCOW file isn't
// compressed anyway, and a swap file must have no holes.  bcachefs's
// no-copy-on-write is an inode option, not a file flag, and it has no swap
// files.  Where the file system can't be told, it is allocated.
func Allocates(fd int) bool {
	var st unix.Statfs_t
	if err := unix.Fstatfs(fd, &st); err != nil {
		return true
	}
	return allocatesType(uint32(st.Type), func() bool {
		flags, err := unix.IoctlGetUint32(fd, unix.FS_IOC_GETFLAGS)
		return err == nil && flags&fsNocowFl != 0
	})
}

// allocatesType is Allocates for the file system whose statfs(2) f_type is
// typ, nocow telling whether the file has FS_NOCOW_FL.
func allocatesType(typ uint32, nocow func() bool) bool {
	switch typ {
	case btrfsSuperMagic:
		return nocow()
	case bcachefsSuperMagic:
		return false
	}
	return true
}
