package restorer

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/restic/restic/internal/fs"
	"github.com/restic/restic/internal/repository"
	rtest "github.com/restic/restic/internal/test"
	"golang.org/x/sys/unix"
)

// With root, on a loop btrfs, where files clone: --clone-from clones, a
// broken hard link is a clone, and an exact restore over a matching tree
// moves no change time.
func TestRestoreExactBtrfs(t *testing.T) {
	mnt := mountLoopFS(t, 512<<20, "mkfs.btrfs", "-q")
	old := rtest.TestTempDir
	rtest.TestTempDir = mnt
	t.Cleanup(func() { rtest.TestTempDir = old })

	src, dst := filepath.Join(mnt, "src"), filepath.Join(mnt, "dst")
	rtest.OK(t, os.WriteFile(src, []byte("probe"), 0o644))
	rtest.OK(t, fs.CloneFile(src, dst, 5, unchecked))
	rtest.OK(t, os.Link(dst, src+"2"))
	cloned, err := fs.BreakHardLink(dst)
	rtest.OK(t, err)
	rtest.Assert(t, cloned, "a hard link on btrfs not broken by a clone")

	t.Run("CloneFrom", TestRestoreExactCloneFrom)
	t.Run("CloneFromOtherContents", TestRestoreExactCloneFromOtherContents)
	t.Run("OverAMatchingTree", TestRestoreExactOverAMatchingTree)
	t.Run("HardLinks", TestRestoreExactHardLinks)
	t.Run("HardLinksKept", TestRestoreExactHardLinksKept)
	t.Run("TempNameCollision", TestRestoreExactTempNameCollision)
	t.Run("CloneFailsSparse", TestRestoreExactCloneFailsSparse)
	t.Run("Label", TestRestoreExactLabel)
	t.Run("OutsideNameKeepsFlags", TestRestoreExactOutsideNameKeepsFlags)
	t.Run("DeleteReplacedLink", TestRestoreExactDeleteReplacedLink)
	t.Run("DeleteReplacedSiblings", TestRestoreExactDeleteReplacedSiblings)
	t.Run("KeptImmutable", TestRestoreExactKeptImmutable)
}

// Under --exact an SELinux label the node hasn't got is removed (a btrfs
// snapshot made exact inherits its base's); elsewhere it stays.
func TestRestoreExactLabel(t *testing.T) {
	repo := repository.TestRepository(t)
	sn, _ := saveSnapshot(t, repo, Snapshot{Nodes: map[string]Node{"f": File{Data: "f"}}}, noopGetGenericAttributes)
	const label = "system_u:object_r:etc_t:s0"
	for _, exact := range []bool{false, true} {
		dst := rtest.TempDir(t)
		f := filepath.Join(dst, "f")
		rtest.OK(t, os.WriteFile(f, []byte("f"), 0o644))
		if err := unix.Lsetxattr(f, selinuxLabel, []byte(label), 0); err != nil {
			t.Skipf("no SELinux label can be set here: %v", err)
		}
		res := NewRestorer(repo, sn, Options{Exact: exact})
		ctx, cancel := context.WithCancel(context.Background())
		_, err := res.RestoreTo(ctx, dst)
		cancel()
		rtest.OK(t, err)
		_, err = unix.Lgetxattr(f, selinuxLabel, nil)
		rtest.Assert(t, exact == (err != nil), "exact %v: label removed: %v (%v)", exact, err != nil, err)
	}
}

// fsImmutableFl is FS_IMMUTABLE_FL (chattr's i).
const fsImmutableFl = 0x10

// inodeFlags returns the inode flags of the file at path, and whether it
// has any to read.
func inodeFlags(path string) (uint32, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer func() { _ = f.Close() }()
	flags, err := unix.IoctlGetUint32(int(f.Fd()), unix.FS_IOC_GETFLAGS)
	return flags, err == nil
}

// setImmutable makes the file at path immutable (chattr +i), skipping the
// test where that can't be done (not root, no inode flags).
func setImmutable(t *testing.T, path string) {
	t.Helper()
	f, err := os.Open(path)
	rtest.OK(t, err)
	defer func() { _ = f.Close() }()
	flags, err := unix.IoctlGetUint32(int(f.Fd()), unix.FS_IOC_GETFLAGS)
	if err == nil {
		err = unix.IoctlSetPointerInt(int(f.Fd()), unix.FS_IOC_SETFLAGS, int(flags|fsImmutableFl))
	}
	if err != nil {
		t.Skipf("can't make %v immutable: %v", path, err)
	}
}

// clearImmutable clears the immutable flag of the file at path, if any.
func clearImmutable(path string) {
	flags, ok := inodeFlags(path)
	if !ok || flags&fsImmutableFl == 0 {
		return
	}
	if f, err := os.Open(path); err == nil {
		_ = unix.IoctlSetPointerInt(int(f.Fd()), unix.FS_IOC_SETFLAGS, int(flags&^fsImmutableFl))
		_ = f.Close()
	}
}

// isImmutable tells whether the file at path is immutable.
func isImmutable(t *testing.T, path string) bool {
	t.Helper()
	flags, ok := inodeFlags(path)
	return ok && flags&fsImmutableFl != 0
}
