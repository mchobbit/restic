package fs

import (
	"bytes"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	rtest "github.com/restic/restic/internal/test"
	"golang.org/x/sys/unix"
)

func TestFiemapLayout(t *testing.T) {
	rtest.Equals(t, uintptr(56), unsafe.Sizeof(fiemapExtent{}))
	rtest.Equals(t, uintptr(32), unsafe.Offsetof(fiemap{}.extents))
}

// Extent flags from <linux/fiemap.h>, none of which makes an extent a gap.
const (
	fiemapExtentUnknown     = 0x2
	fiemapExtentDelalloc    = 0x4
	fiemapExtentDataInline  = 0x200
	fiemapExtentUnwritten   = 0x800
	fiemapExtentShared      = 0x2000
	fiemapExtentNotAligned  = 0x100
	fiemapExtentEncoded     = 0x8
	fiemapExtentDataEncrypt = 0x80
)

// fakeFiemap pages the extents of a simulated file as FIEMAP does: those
// over [start, size), from the one that holds start, at most per of them.
type fakeFiemap struct {
	extents []fiemapExtent // in order; the last with fiemapExtentLast
	per     int
	pages   int
	failAt  int // the page (from 1) that fails with EIO; 0: none
}

func (f *fakeFiemap) page(size int64) func(start uint64) ([]fiemapExtent, error) {
	return func(start uint64) ([]fiemapExtent, error) {
		f.pages++
		if f.pages == f.failAt {
			return nil, unix.EIO
		}
		var out []fiemapExtent
		for _, e := range f.extents {
			if e.logical+e.length <= start || e.logical >= uint64(size) {
				continue
			}
			if len(out) == f.per {
				break
			}
			out = append(out, e)
		}
		return out, nil
	}
}

func ext(logical, length uint64, flags uint32) fiemapExtent {
	return fiemapExtent{logical: logical, length: length, flags: flags}
}

func TestFiemapExtentsGap(t *testing.T) {
	const last = fiemapExtentLast
	const size = 100 << 12
	k := func(blocks uint64) uint64 { return blocks << 12 }

	for _, test := range []struct {
		name      string
		size      int64
		extents   []fiemapExtent
		per       int
		failAt    int
		want      bool
		wantErr   error
		wantPages int
	}{
		{"no extents: all hole", size, nil, 64, 0, true, nil, 1},
		{"one extent", size, []fiemapExtent{ext(0, k(100), last)}, 64, 0, false, nil, 1},
		{"one extent past the size", size, []fiemapExtent{ext(0, k(200), last)}, 64, 0, false, nil, 1},
		{"gap at the start", size, []fiemapExtent{ext(k(1), k(99), last)}, 64, 0, true, nil, 1},
		{"gap in the middle", size, []fiemapExtent{
			ext(0, k(40), 0), ext(k(41), k(59), last),
		}, 64, 0, true, nil, 1},
		{"gap at the tail", size, []fiemapExtent{ext(0, k(99), last)}, 64, 0, true, nil, 1},
		// The extents end before the size, and the last isn't flagged as
		// the file's last (a range cut short): the next page has none.
		{"gap at the tail, no last flag", size, []fiemapExtent{ext(0, k(99), 0)}, 64, 0, true, nil, 2},
		{"unwritten extents cover it", size, []fiemapExtent{
			ext(0, k(1), 0), ext(k(1), k(49), fiemapExtentUnwritten), ext(k(50), k(50), fiemapExtentUnwritten|last),
		}, 64, 0, false, nil, 1},
		{"delalloc, unknown, inline, shared, encoded cover it", size, []fiemapExtent{
			ext(0, k(10), fiemapExtentDelalloc|fiemapExtentUnknown),
			ext(k(10), k(10), fiemapExtentDataInline|fiemapExtentNotAligned),
			ext(k(20), k(10), fiemapExtentShared),
			ext(k(30), k(10), fiemapExtentEncoded|fiemapExtentDataEncrypt),
			ext(k(40), k(60), last),
		}, 64, 0, false, nil, 1},
		{"overlapping extents", size, []fiemapExtent{ext(0, k(60), 0), ext(k(30), k(70), last)}, 64, 0, false, nil, 1},
		{"last extent past the size", size, []fiemapExtent{ext(0, k(100), 0), ext(k(200), k(1), last)}, 64, 0, false, nil, 1},
		{"a size not a block multiple", size - 100, []fiemapExtent{ext(0, k(100), last)}, 64, 0, false, nil, 1},
		{"extent length wraps", size, []fiemapExtent{ext(0, k(1), 0), ext(k(1), math.MaxUint64, last)}, 64, 0, false, nil, 1},
		{"empty file", 0, nil, 64, 0, false, nil, 0},
		{"FIEMAP fails", size, []fiemapExtent{ext(0, k(100), last)}, 64, 1, false, unix.EIO, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := &fakeFiemap{extents: test.extents, per: test.per, failAt: test.failAt}
			got, err := fiemapExtentsGap(test.size, f.page(test.size))
			rtest.Assert(t, errors.Is(err, test.wantErr), "error %v, want %v", err, test.wantErr)
			rtest.Equals(t, test.want, got)
			rtest.Equals(t, test.wantPages, f.pages)
		})
	}

	// Many extents, a few per page: every page is asked for, each from
	// where the last one ended.
	contiguous := func(n int, gapAt int) []fiemapExtent {
		var out []fiemapExtent
		var off uint64
		for i := range n {
			if i == gapAt {
				off += k(1)
			}
			out = append(out, ext(off, k(1), fiemapExtentUnwritten*uint32(i%2)))
			off += k(1)
		}
		out[len(out)-1].flags |= last
		return out
	}
	f := &fakeFiemap{extents: contiguous(100, -1), per: 3}
	got, err := fiemapExtentsGap(size, f.page(size))
	rtest.OK(t, err)
	rtest.Assert(t, !got, "contiguous extents over pages: a gap")
	rtest.Equals(t, 34, f.pages)

	f = &fakeFiemap{extents: contiguous(99, 70), per: 3}
	got, err = fiemapExtentsGap(size, f.page(size))
	rtest.OK(t, err)
	rtest.Assert(t, got, "gap in page 24 not found")
	rtest.Equals(t, 24, f.pages)

	f = &fakeFiemap{extents: contiguous(100, -1), per: 3, failAt: 5}
	got, err = fiemapExtentsGap(size, f.page(size))
	rtest.Assert(t, errors.Is(err, unix.EIO), "error %v, want EIO", err)
	rtest.Assert(t, !got, "a failed page gave a gap")

	// A page that doesn't move past its start is no answer.
	pages := 0
	got, err = fiemapExtentsGap(size, func(uint64) ([]fiemapExtent, error) {
		pages++
		return []fiemapExtent{ext(0, k(10), 0)}, nil
	})
	rtest.Assert(t, errors.Is(err, errFiemapStuck), "error %v, want errFiemapStuck", err)
	rtest.Assert(t, !got, "a stuck FIEMAP gave a gap")
	rtest.Equals(t, 2, pages)
}

// fiemapTestDir is where the real-file FIEMAP tests make their files:
// BKO_TEST_FIEMAP_DIR (a directory on ext4 or XFS: the test directory may
// be on tmpfs, which has no FIEMAP), else the test directory.
func fiemapTestDir(t *testing.T) string {
	dir := os.Getenv("BKO_TEST_FIEMAP_DIR")
	if dir == "" {
		return rtest.TempDir(t)
	}
	dir, err := os.MkdirTemp(dir, "bko-fiemap-")
	rtest.OK(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// fiemapOf tells whether the file at path has a gap in its extents, and
// how many FIEMAP pages that took; skipped where FIEMAP is unsupported.
func fiemapOf(t *testing.T, path string) (bool, int) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	rtest.OK(t, err)
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	rtest.OK(t, unix.Fstat(fd, &st))
	fm, pages := new(fiemap), 0
	gap, err := fiemapExtentsGap(st.Size, func(start uint64) ([]fiemapExtent, error) {
		pages++
		return fiemapPage(fd, fm, start, uint64(st.Size))
	})
	if err != nil {
		return false, -1 // the caller skips
	}
	direct, err := fiemapGap(fd, st.Size)
	rtest.OK(t, err)
	rtest.Equals(t, gap, direct)
	return gap, pages
}

// Real files: one fallocate'd with a written head (unwritten extents, which
// SEEK_HOLE may take for holes) has no holes; one made sparse by truncate,
// and a dense one, are decided as before.
func TestHasHolesFiemapFiles(t *testing.T) {
	dir := fiemapTestDir(t)
	create := func(t *testing.T, name string, fill func(f *os.File) error) (string, *ExtendedFileInfo) {
		path := filepath.Join(dir, name)
		f, err := os.Create(path)
		rtest.OK(t, err)
		rtest.OK(t, fill(f))
		rtest.OK(t, f.Sync())
		rtest.OK(t, f.Close())
		fi, err := os.Lstat(path)
		rtest.OK(t, err)
		return path, ExtendedStat(fi)
	}
	sparse := func(t *testing.T, path string, fi *ExtendedFileInfo) bool {
		node, err := nodeFromFileInfo(path, fi, false, t.Logf)
		rtest.OK(t, err)
		sparse, err := node.Sparse()
		rtest.OK(t, err)
		return sparse
	}
	seekHoleAt := func(t *testing.T, path string) int64 {
		f, err := os.Open(path)
		rtest.OK(t, err)
		defer func() { _ = f.Close() }()
		hole, err := f.Seek(0, unix.SEEK_HOLE)
		if err != nil {
			return -1
		}
		return hole
	}
	const size = 2 << 20

	t.Run("dense", func(t *testing.T) {
		path, fi := create(t, "dense", func(f *os.File) error {
			_, err := f.Write(bytes.Repeat([]byte{1}, size))
			return err
		})
		rtest.Assert(t, !sparse(t, path, fi), "dense file marked sparse")
		rtest.Assert(t, !HasHolesToFill(path, size), "dense file has holes to fill")
		if gap, pages := fiemapOf(t, path); pages > 0 {
			rtest.Assert(t, !gap, "dense file: a FIEMAP gap")
		}
	})

	t.Run("truncated sparse", func(t *testing.T) {
		path, fi := create(t, "holes", func(f *os.File) error {
			if _, err := f.WriteAt([]byte("data"), size/2); err != nil {
				return err
			}
			return f.Truncate(size)
		})
		if fi.Blocks*512 >= fi.Size {
			t.Skipf("no holes on this file system (%d blocks)", fi.Blocks)
		}
		rtest.Assert(t, sparse(t, path, fi), "file with holes not marked sparse")
		if gap, pages := fiemapOf(t, path); pages > 0 {
			rtest.Assert(t, gap, "file with holes: no FIEMAP gap")
		}
	})

	// Preallocated, then every other block written: the written and
	// unwritten extents alternate, many pages of them where the file
	// system maps them apart (ext4, XFS), and leave no gap.
	t.Run("preallocated", func(t *testing.T) {
		path, fi := create(t, "preallocated", func(f *os.File) error {
			err := unix.Fallocate(int(f.Fd()), 0, 0, size)
			if errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOSYS) {
				t.Skipf("no fallocate here: %v", err)
			}
			if err != nil {
				return err
			}
			block := bytes.Repeat([]byte{1}, 4096)
			for off := int64(0); off < size; off += 2 * 4096 {
				if _, err := f.WriteAt(block, off); err != nil {
					return err
				}
			}
			return nil
		})
		if fi.Blocks*512 < fi.Size {
			t.Skipf("fallocate allocated nothing here (%d blocks)", fi.Blocks)
		}
		gap, pages := fiemapOf(t, path)
		t.Logf("SEEK_HOLE at %d of %d, %d blocks, FIEMAP gap %v in %d pages", seekHoleAt(t, path), fi.Size, fi.Blocks, gap, pages)
		if pages > 0 {
			rtest.Assert(t, !gap, "preallocated file: a FIEMAP gap")
		}
		rtest.Assert(t, !sparse(t, path, fi), "preallocated file marked sparse")
		rtest.Assert(t, !HasHolesToFill(path, size), "preallocated file has holes to fill")

		// The same with only its head written.
		path, fi = create(t, "head", func(f *os.File) error {
			if err := unix.Fallocate(int(f.Fd()), 0, 0, size); err != nil {
				return err
			}
			_, err := f.WriteAt(bytes.Repeat([]byte{1}, 4096), 0)
			return err
		})
		gap, pages = fiemapOf(t, path)
		t.Logf("head: SEEK_HOLE at %d of %d, %d blocks, FIEMAP gap %v in %d pages", seekHoleAt(t, path), fi.Size, fi.Blocks, gap, pages)
		if pages > 0 {
			rtest.Assert(t, !gap, "preallocated file with a written head: a FIEMAP gap")
		}
		rtest.Assert(t, !sparse(t, path, fi), "preallocated file with a written head marked sparse")
		rtest.Assert(t, !HasHolesToFill(path, size), "preallocated file with a written head has holes to fill")
	})

	// Holes the blocks hide (S3's rule 3): the alternating written and
	// unwritten extents need a mapping tree of blocks of its own (ext4's
	// extent tree, XFS's bmap btree), which st_blocks counts, so a hole
	// punched in one block leaves blocks enough for the size.  Marked
	// sparse, and filled by a restore over it.
	t.Run("hidden hole", func(t *testing.T) {
		path, fi := create(t, "hidden", func(f *os.File) error {
			fd := int(f.Fd())
			err := unix.Fallocate(fd, 0, 0, size)
			if errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOSYS) {
				t.Skipf("no fallocate here: %v", err)
			}
			if err != nil {
				return err
			}
			block := bytes.Repeat([]byte{1}, 4096)
			for off := int64(0); off < size; off += 2 * 4096 {
				if _, err := f.WriteAt(block, off); err != nil {
					return err
				}
			}
			if err := f.Sync(); err != nil {
				return err
			}
			err = unix.Fallocate(fd, unix.FALLOC_FL_PUNCH_HOLE|unix.FALLOC_FL_KEEP_SIZE, size/2+4096, 4096)
			if errors.Is(err, unix.EOPNOTSUPP) {
				t.Skipf("no hole punching here: %v", err)
			}
			return err
		})
		gap, pages := fiemapOf(t, path)
		t.Logf("SEEK_HOLE at %d of %d, %d blocks, FIEMAP gap %v in %d pages", seekHoleAt(t, path), fi.Size, fi.Blocks, gap, pages)
		if fi.Blocks*512 < fi.Size {
			t.Skipf("the blocks show the hole here (%d blocks)", fi.Blocks)
		}
		if pages <= 0 {
			t.Skip("no FIEMAP here")
		}
		rtest.Assert(t, gap, "punched hole: no FIEMAP gap")
		rtest.Assert(t, sparse(t, path, fi), "file with a hidden hole not marked sparse")
		if !HasHolesToFill(path, size) {
			t.Skip("no holes to fill on this file system")
		}
		filled, err := FillHoles(path, size)
		rtest.OK(t, err)
		rtest.Assert(t, filled, "hidden hole not filled")
		rtest.Assert(t, !HasHolesToFill(path, size), "holes to fill after FillHoles")
	})
}
