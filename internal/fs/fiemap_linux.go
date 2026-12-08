package fs

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/unix"
)

// FS_IOC_FIEMAP, from <linux/fs.h>: _IOWR('f', 11, struct fiemap), the same
// number on every architecture (struct fiemap is 32 bytes).  x/sys/unix
// lacks it.
const fsIOCFiemap = 0xc020660b

// fiemapExtentLast is FIEMAP_EXTENT_LAST: the file's last extent.
const fiemapExtentLast = 0x1

// fiemapPageExtents is how many extents one FS_IOC_FIEMAP call asks for.
const fiemapPageExtents = 64

// fiemapExtent is <linux/fiemap.h>'s struct fiemap_extent (56 bytes).
type fiemapExtent struct {
	logical    uint64 // fe_logical: the extent's offset in the file
	physical   uint64 // fe_physical
	length     uint64 // fe_length
	reserved64 [2]uint64
	flags      uint32 // fe_flags
	reserved   [3]uint32
}

// fiemap is <linux/fiemap.h>'s struct fiemap (32 bytes) with room for
// fiemapPageExtents extents after it.
type fiemap struct {
	start         uint64 // fm_start
	length        uint64 // fm_length
	flags         uint32 // fm_flags
	mappedExtents uint32 // fm_mapped_extents
	extentCount   uint32 // fm_extent_count
	reserved      uint32
	extents       [fiemapPageExtents]fiemapExtent
}

// errFiemapStuck is a FIEMAP answer that doesn't move past the offset it was
// asked from: no answer.
var errFiemapStuck = errors.New("FIEMAP gave no extent past the offset asked")

// fiemapGap tells whether the extents of the file open as fd leave a gap
// anywhere in [0, size), by FS_IOC_FIEMAP (fiemapExtentsGap; S3's rule 3).
// The extents are mapped as they are, without FIEMAP_FLAG_SYNC.
func fiemapGap(fd int, size int64) (bool, error) {
	fm := new(fiemap)
	return fiemapExtentsGap(size, func(start uint64) ([]fiemapExtent, error) {
		return fiemapPage(fd, fm, start, uint64(size))
	})
}

// fiemapPage maps the extents of the file open as fd over [start, end) into
// fm, at most fiemapPageExtents of them, and returns them.
func fiemapPage(fd int, fm *fiemap, start, end uint64) ([]fiemapExtent, error) {
	*fm = fiemap{start: start, length: end - start, extentCount: fiemapPageExtents}
	err := ignoringEINTR(func() error {
		_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), fsIOCFiemap, uintptr(unsafe.Pointer(fm)))
		if errno != 0 {
			return errno
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return fm.extents[:min(fm.mappedExtents, fiemapPageExtents)], nil
}

// fiemapExtentsGap tells whether the extents that page gives leave a gap
// anywhere in [0, size), the tail past the last extent included (S3's rule
// 3).  page(start) gives the extents over [start, size), in order, as FIEMAP
// does: from the one that holds start, at most a page of them.  Every extent
// counts as allocated, whatever its flags (unwritten, delayed allocation,
// unknown, inline, ...).  Pages are asked for until one ends with the last
// extent (FIEMAP_EXTENT_LAST), or the extents reach size; a page without
// extents leaves the rest a gap.  An error, or a page that doesn't move past
// its start, is returned.
func fiemapExtentsGap(size int64, page func(start uint64) ([]fiemapExtent, error)) (bool, error) {
	if size <= 0 {
		return false, nil
	}
	end := uint64(size)
	var covered uint64 // [0, covered) is allocated
	for covered < end {
		extents, err := page(covered)
		if err != nil {
			return false, err
		}
		if len(extents) == 0 {
			return true, nil
		}
		from := covered
		for _, e := range extents {
			if e.logical > covered {
				return true, nil
			}
			if e.logical+e.length < e.logical {
				covered = end // wraps: to the end of everything
			} else if e.logical+e.length > covered {
				covered = e.logical + e.length
			}
			if covered >= end {
				return false, nil
			}
			if e.flags&fiemapExtentLast != 0 {
				return true, nil
			}
		}
		if covered == from {
			return false, errFiemapStuck
		}
	}
	return false, nil
}
