//go:build !windows

package fs

// hasHoles tells whether a regular file of size bytes, with blocks 512-byte
// blocks allocated, has holes (BackOtter's rule S3, which rustic follows
// too).  firstHole, where the OS has SEEK_HOLE, returns the offset of the
// file's first hole (its size if it has none); fiemapGap, where it has
// FIEMAP (Linux and Android), tells whether the file's extents leave a gap
// anywhere in [0, size) (fiemapExtentsGap).  Either is nil where the OS has
// none.
//
// Fewer blocks than the size (S3's rule 2) only say the file may have holes:
// a file on a compressed file system has few blocks and none.  SEEK_HOLE
// answers; where it can't (EINVAL, ENOTSUP or EOPNOTSUPP, ENOTTY: a file
// system without it), the blocks decide, as on an OS without it.  Any other
// error (ENXIO, EACCES, a failed open, ...) means no holes.  FIEMAP isn't
// asked.
//
// Blocks enough for the size (rule 3) may still hide holes: ext4 counts its
// extent tree's blocks in st_blocks, so a file with a few 4 KiB holes can
// show as many blocks as its size needs (mx25's locale-archive).  Without
// FIEMAP such a file has no holes, as before, and nothing is asked.  With
// it, SEEK_HOLE is asked first: a hole at or past the size, or any error
// (the JFS/nilfs2 short cut's EOPNOTSUPP too), means no holes, so a dense
// file never pays for FIEMAP.  A hole before the size is then believed only
// if FIEMAP finds a gap: a preallocated file (a swap file) has unwritten
// extents, which SEEK_HOLE may report as holes but FIEMAP counts as
// allocated.  A FIEMAP error means no holes.  On a file system without
// FIEMAP (fsWithoutFiemap: Linux's noFiemapFS, ZFS, tmpfs, NFS, ...) the
// answer could only be "no holes", so neither is asked.
func hasHoles(size, blocks int64, fsWithoutFiemap bool, firstHole func() (int64, error), fiemapGap func() (bool, error)) bool {
	if size <= 0 {
		return false
	}
	if blocks*512 >= size {
		if fsWithoutFiemap || firstHole == nil || fiemapGap == nil {
			return false
		}
		if hole, err := firstHole(); err != nil || hole >= size {
			return false
		}
		gap, err := fiemapGap()
		return err == nil && gap
	}
	if firstHole == nil {
		return true
	}
	hole, err := firstHole()
	if err != nil {
		return unsupportedErr(err)
	}
	return hole < size
}
