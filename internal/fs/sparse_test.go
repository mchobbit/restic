//go:build !windows

package fs

import (
	"errors"
	"syscall"
	"testing"

	rtest "github.com/restic/restic/internal/test"
)

// probes counts the SEEK_HOLE and FIEMAP calls hasHoles makes.
type probes struct {
	seeks, fiemaps int
}

func (p *probes) hole(off int64, err error) func() (int64, error) {
	return func() (int64, error) { p.seeks++; return off, err }
}

func (p *probes) gap(gap bool, err error) func() (bool, error) {
	return func() (bool, error) { p.fiemaps++; return gap, err }
}

// S3's rules 1 and 2 (and rule 3 where the OS has no FIEMAP): the blocks,
// then SEEK_HOLE, decide; FIEMAP is never asked.
func TestHasHoles(t *testing.T) {
	type seek struct {
		off int64
		err error
	}
	for _, test := range []struct {
		name         string
		size, blocks int64
		hole         *seek // nil: no SEEK_HOLE
		want         bool
		wantSeek     bool
	}{
		{"empty", 0, 0, &seek{0, nil}, false, false},
		{"dense", 4096, 8, &seek{0, nil}, false, false},
		{"last block part used", 4000, 8, &seek{0, nil}, false, false},
		{"preallocated beyond its size", 4096, 64, &seek{0, nil}, false, false},
		{"all hole", 1 << 30, 0, &seek{0, nil}, true, true},
		{"hole in the middle", 1 << 20, 8, &seek{4096, nil}, true, true},
		{"compressed, no holes", 1 << 20, 8, &seek{1 << 20, nil}, false, true},
		// The file system can't answer: the blocks decide.
		{"SEEK_HOLE EINVAL", 1 << 20, 8, &seek{0, syscall.EINVAL}, true, true},
		{"SEEK_HOLE EOPNOTSUPP", 1 << 20, 8, &seek{0, syscall.EOPNOTSUPP}, true, true},
		{"SEEK_HOLE ENOTSUP", 1 << 20, 8, &seek{0, syscall.ENOTSUP}, true, true},
		{"SEEK_HOLE ENOTTY", 1 << 20, 8, &seek{0, syscall.ENOTTY}, true, true},
		// Any other error: no holes.
		{"SEEK_HOLE ENXIO", 1 << 20, 8, &seek{0, syscall.ENXIO}, false, true},
		{"SEEK_HOLE EACCES", 1 << 20, 8, &seek{0, syscall.EACCES}, false, true},
		{"SEEK_HOLE EWOULDBLOCK", 1 << 20, 8, &seek{0, syscall.EWOULDBLOCK}, false, true},
		{"no SEEK_HOLE", 1 << 20, 8, nil, true, false},
		{"no SEEK_HOLE, dense", 1 << 20, 2048, nil, false, false},
	} {
		// Without FIEMAP (every OS but Linux), and with it: fewer blocks
		// than the size never ask FIEMAP.
		for _, withFiemap := range []bool{false, true} {
			if withFiemap && test.blocks*512 >= test.size {
				continue // rule 3 with FIEMAP: TestHasHolesHidden
			}
			name := test.name
			if withFiemap {
				name += ", FIEMAP"
			}
			t.Run(name, func(t *testing.T) {
				var p probes
				var firstHole func() (int64, error)
				if test.hole != nil {
					firstHole = p.hole(test.hole.off, test.hole.err)
				}
				var gap func() (bool, error)
				if withFiemap {
					gap = p.gap(true, nil)
				}
				rtest.Equals(t, test.want, hasHoles(test.size, test.blocks, false, firstHole, gap))
				rtest.Equals(t, test.wantSeek, p.seeks == 1)
				rtest.Equals(t, 0, p.fiemaps)
			})
		}
	}
}

// S3's rule 3: blocks enough for the size, where the OS has FIEMAP.
// SEEK_HOLE is asked first; a hole before the size is believed only if
// FIEMAP finds a gap in the extents.
func TestHasHolesHidden(t *testing.T) {
	const size = 1 << 20
	const blocks = size/512 + 8 // the extent tree's blocks too
	for _, test := range []struct {
		name        string
		blocks      int64
		hole        int64
		holeErr     error
		gap         bool
		gapErr      error
		want        bool
		wantFiemaps int
	}{
		{"hidden holes", blocks, 4096, nil, true, nil, true, 1},
		{"hidden holes, exactly the size's blocks", size / 512, 0, nil, true, nil, true, 1},
		{"preallocated: unwritten extents, no gap", blocks, 4096, nil, false, nil, false, 1},
		{"preallocated from 0", blocks, 0, nil, false, nil, false, 1},
		{"FIEMAP EOPNOTSUPP", blocks, 4096, nil, true, syscall.EOPNOTSUPP, false, 1},
		{"FIEMAP ENOTTY", blocks, 4096, nil, true, syscall.ENOTTY, false, 1},
		{"FIEMAP EINVAL", blocks, 4096, nil, true, syscall.EINVAL, false, 1},
		{"FIEMAP EIO", blocks, 4096, nil, true, syscall.EIO, false, 1},
		{"FIEMAP stuck", blocks, 4096, nil, true, errors.New("FIEMAP stuck"), false, 1},
		// A dense file: SEEK_HOLE finds no hole before the size.
		{"dense", blocks, size, nil, true, nil, false, 0},
		{"SEEK_HOLE past the size", blocks, size + 4096, nil, true, nil, false, 0},
		// Any SEEK_HOLE error: no holes (the JFS/nilfs2 short cut's
		// EOPNOTSUPP too: there the blocks decide).
		{"SEEK_HOLE EOPNOTSUPP", blocks, 0, syscall.EOPNOTSUPP, true, nil, false, 0},
		{"SEEK_HOLE EINVAL", blocks, 0, syscall.EINVAL, true, nil, false, 0},
		{"SEEK_HOLE ENXIO", blocks, 0, syscall.ENXIO, true, nil, false, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			var p probes
			got := hasHoles(size, test.blocks, false, p.hole(test.hole, test.holeErr), p.gap(test.gap, test.gapErr))
			rtest.Equals(t, test.want, got)
			rtest.Equals(t, 1, p.seeks)
			rtest.Equals(t, test.wantFiemaps, p.fiemaps)
		})
	}

	// No SEEK_HOLE, or no FIEMAP: no holes, and nothing asked.
	var p probes
	rtest.Assert(t, !hasHoles(size, blocks, false, nil, p.gap(true, nil)), "no SEEK_HOLE: holes")
	rtest.Assert(t, !hasHoles(size, blocks, false, p.hole(0, nil), nil), "no FIEMAP: holes")
	rtest.Equals(t, probes{}, p)

	// An empty file asks nothing.
	rtest.Assert(t, !hasHoles(0, 8, false, p.hole(0, nil), p.gap(true, nil)), "empty file: holes")
	rtest.Equals(t, probes{}, p)
}

// S3's rule 3 on a file system without FIEMAP (noFiemapFS: ZFS, tmpfs, NFS,
// FUSE, ceph, JFS, nilfs2): no holes, and neither SEEK_HOLE nor FIEMAP is
// asked.  Fewer blocks than the size (rule 2) still ask SEEK_HOLE alone.
func TestHasHolesNoFiemap(t *testing.T) {
	const size = 1 << 20
	hole := func() (int64, error) {
		t.Fatal("SEEK_HOLE asked on a file system without FIEMAP")
		return 0, nil
	}
	gap := func() (bool, error) {
		t.Fatal("FIEMAP asked on a file system without FIEMAP")
		return false, nil
	}
	for _, blocks := range []int64{size / 512, size/512 + 8, 2 * size / 512} {
		rtest.Assert(t, !hasHoles(size, blocks, true, hole, gap), "%d blocks: holes", blocks)
	}

	for _, test := range []struct {
		name string
		off  int64
		err  error
		want bool
	}{
		{"hole", 4096, nil, true},
		{"no hole", size, nil, false},
		{"SEEK_HOLE EOPNOTSUPP", 0, syscall.EOPNOTSUPP, true},
	} {
		var p probes
		rtest.Equals(t, test.want, hasHoles(size, 8, true, p.hole(test.off, test.err), p.gap(true, nil)))
		rtest.Equals(t, probes{seeks: 1}, p)
	}
}
