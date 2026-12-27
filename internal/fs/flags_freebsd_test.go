//go:build freebsd

package fs

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/restic/restic/internal/data"
	rtest "github.com/restic/restic/internal/test"
	"golang.org/x/sys/unix"
)

// TestZFSThroughNullfs: a file is on ZFS whatever statfs(2) calls its mount:
// with TMPDIR under a nullfs mount of a ZFS dataset
// (BKO_TEST_NULLFS_LOWER=zfs says so; of another file system, any other
// value), a new file's archive flag gets no attribute, and a cleared one gets
// 0.  On ZFS itself and on UFS as before.  As rustic-bko's
// on_zfs_by_what_the_file_answers.
func TestZFSThroughNullfs(t *testing.T) {
	dir := t.TempDir()
	var st unix.Statfs_t
	rtest.OK(t, unix.Statfs(dir, &st))
	fstype := unix.ByteSliceToString(st.Fstypename[:])
	zfs := fstype == "zfs"
	if fstype == "nullfs" {
		lower := os.Getenv("BKO_TEST_NULLFS_LOWER")
		if lower == "" {
			t.Skip("TMPDIR on nullfs, BKO_TEST_NULLFS_LOWER not set")
		}
		zfs = lower == "zfs"
	}

	file, link := filepath.Join(dir, "f"), filepath.Join(dir, "l")
	rtest.OK(t, os.WriteFile(file, []byte("x"), 0o600))
	rtest.OK(t, os.Symlink("f", link))

	// ZFS answers by its holes or, from OpenZFS 2.4 on, the project ioctl.
	var fst unix.Stat_t
	rtest.OK(t, unix.Lstat(file, &fst))
	for path, typ := range map[string]data.NodeType{file: data.NodeTypeFile, dir: data.NodeTypeDir} {
		if holesAsOldZFS(path) {
			rtest.Assert(t, zfs, "%v has ZFS's holes", fstype)
			continue
		}
		answer, known := answersAsZFS(path, typ, fst.Dev)
		rtest.Assert(t, known && answer == zfs, "%v answers as ZFS: %v, known %v", fstype, answer, known)
	}

	flags := func(path string, typ data.NodeType) (uint32, bool) {
		t.Helper()
		zfsDevices.Delete(fst.Dev) // each asked itself
		fi, err := os.Lstat(path)
		rtest.OK(t, err)
		node := &data.Node{Type: typ}
		rtest.OK(t, nodeFillFileFlags(node, path, ExtendedStat(fi)))
		var v uint32
		ok, err := node.GenericAttribute(fileFlagsAttribute, &v)
		rtest.OK(t, err)
		return v, ok
	}
	for path, typ := range map[string]data.NodeType{
		file: data.NodeTypeFile, dir: data.NodeTypeDir, link: data.NodeTypeSymlink,
	} {
		v, ok := flags(path, typ)
		rtest.Assert(t, !ok, "%v: a new %v's flags recorded: %#x", fstype, typ, v)

		// The archive flag cleared, as install(1) leaves it: 0 on ZFS.
		rtest.OK(t, restoreFileFlags(path, typ, 0, nil))
		v, ok = flags(path, typ)
		rtest.Equals(t, zfs, ok)
		rtest.Equals(t, uint32(0), v)
	}
}
