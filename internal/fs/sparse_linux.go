package fs

import (
	"slices"

	"github.com/restic/restic/internal/data"
)

// On Linux, nodeFillFileFlags marks a file with holes, through the descriptor
// it opens for the flags and project ID anyway.
func nodeFillSparse(_ *data.Node, _ string, _ *ExtendedFileInfo) {}

// statfs(2)'s f_type on the file systems whose SEEK_HOLE is the kernel's
// generic one, which finds no hole before the size (Linux 6.12): JFS and
// nilfs2.  Neither compresses nor keeps data in the inode, so their blocks
// tell holes apart (S3).
const (
	jfsSuperMagic   = 0x3153464a // JFS_SUPER_MAGIC
	nilfsSuperMagic = 0x3434     // NILFS_SUPER_MAGIC
)

// genericSeekHole tells whether the file open as fd, on device dev, is on a
// file system whose SEEK_HOLE can't find holes (jfsSuperMagic,
// nilfsSuperMagic).
func genericSeekHole(fd int, dev uint64) bool {
	return isOn(fd, dev, jfsSuperMagic) || isOn(fd, dev, nilfsSuperMagic)
}

// noFiemapFS are statfs(2)'s f_type on the file systems without
// FS_IOC_FIEMAP, where S3's rule 3 (blocks enough for the size) could only
// end in "no holes": there the file isn't probed at all, neither SEEK_HOLE
// nor FIEMAP.  SEEK_HOLE on a ZFS file with dirty data waits for a txg sync
// (zfs_dmu_offset_next_sync=1), and on NFS and FUSE costs a round trip per
// dense file.  Fewer blocks than the size (rule 2) still ask SEEK_HOLE.
// rustic_core's twin is the list in crates/core/src/backend/osattrs/sparse.rs:
// keep the two the same, so both tools give a file the same node.
var noFiemapFS = []uint32{
	zfsSuperMagic,   // ZFS 0x2fc12fc1
	0x01021994,      // TMPFS_MAGIC
	0x6969,          // NFS_SUPER_MAGIC
	0x65735546,      // FUSE_SUPER_MAGIC
	0x00c36400,      // CEPH_SUPER_MAGIC
	jfsSuperMagic,   // genericSeekHole's
	nilfsSuperMagic, // genericSeekHole's
}

// noFiemap tells whether the file open as fd, on device dev, is on a file
// system in noFiemapFS, through fsTypes' per-device cache.  A failed
// fstatfs(2) says no: the probes then answer as before.
func noFiemap(fd int, dev uint64) bool {
	typ, ok := fsType(fd, dev)
	return ok && slices.Contains(noFiemapFS, typ)
}
