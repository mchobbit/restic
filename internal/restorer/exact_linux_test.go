package restorer

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/restic/restic/internal/data"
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
	rtest.OK(t, fs.CloneFile(src, dst, 5))
	rtest.OK(t, os.Link(dst, src+"2"))
	cloned, err := fs.BreakHardLink(dst)
	rtest.OK(t, err)
	rtest.Assert(t, cloned, "a hard link on btrfs not broken by a clone")

	t.Run("CloneFrom", TestRestoreExactCloneFrom)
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

// addInodeFlags adds flags to those of the file at path (chattr +...),
// skipping the test where that can't be done.
func addInodeFlags(t *testing.T, path string, add uint32) {
	t.Helper()
	f, err := os.Open(path)
	rtest.OK(t, err)
	defer func() { _ = f.Close() }()
	flags, err := unix.IoctlGetUint32(int(f.Fd()), unix.FS_IOC_GETFLAGS)
	if err == nil {
		err = unix.IoctlSetPointerInt(int(f.Fd()), unix.FS_IOC_SETFLAGS, int(flags|add))
	}
	if err != nil {
		t.Skipf("can't set inode flags of %v: %v", path, err)
	}
	flags, ok := inodeFlags(path)
	rtest.Assert(t, ok && flags&add == add, "%v: flags %#x not set: %#x", path, add, flags)
}

// In a snapshot from BackOtter a node without inode flags had none: an
// --exact restore clears those the target got since (here nodump and noatime,
// which a file's owner may set and clear), and then has nothing left to
// change.
func TestRestoreExactClearsAbsentInodeFlags(t *testing.T) {
	const nodump, noatime = 0x40, 0x80 // FS_NODUMP_FL (d), FS_NOATIME_FL (A)
	tmp := rtest.TempDir(t)
	src, dst := filepath.Join(tmp, "src"), filepath.Join(tmp, "dst")
	rtest.OK(t, os.MkdirAll(filepath.Join(src, "d"), 0o755))
	rtest.OK(t, os.WriteFile(filepath.Join(src, "f"), []byte("f"), 0o644))
	repo := repository.TestRepository(t)
	sn, node := exactBackup(t, repo, src)
	sn.ProgramVersion = "restic 0.20.0" + data.BackOtterBuild + ".4"
	restore := func() {
		res := NewRestorer(repo, sn, Options{Exact: true})
		res.TargetNode = node
		exactRestoreWith(t, res, dst)
	}
	restore()

	added := map[string]uint32{"f": nodump | noatime, "d": nodump}
	for name, flags := range added {
		addInodeFlags(t, filepath.Join(dst, name), flags)
	}
	restore()
	for name, add := range added {
		flags, ok := inodeFlags(filepath.Join(dst, name))
		rtest.Assert(t, ok, "%v: no inode flags", name)
		if flags&add != 0 {
			t.Errorf("%v keeps flags %#x, which its node hasn't got (flags %#x)", name, flags&add, flags)
		}
	}

	keepAtimes := readsKeepAtimes(t, tmp)
	before := inodes(t, dst)
	restore()
	after := inodes(t, dst)
	if !keepAtimes {
		before, after = withoutChangeTimes(before), withoutChangeTimes(after)
	}
	rtest.Equals(t, strings.Join(before, "\n"), strings.Join(after, "\n"), "a further exact restore")
}

// With root, on a loop btrfs: a file backed up with no-copy-on-write (C) and
// restored over a copy made again without it (a swap file, a VM image) gets
// it back, or the restore says that it didn't: btrfs ignores C on a file
// with data, without an error.
func TestRestoreNoCOWOverDataNotSilent(t *testing.T) {
	const nocow = 0x00800000 // FS_NOCOW_FL (C)
	mnt := mountLoopFS(t, 256<<20, "mkfs.btrfs", "-q")
	src := filepath.Join(mnt, "src")
	rtest.OK(t, os.Mkdir(src, 0o755))
	contents := bytes.Repeat([]byte("s"), 1<<16)
	rtest.OK(t, os.WriteFile(filepath.Join(src, "swapfile"), nil, 0o600))
	addInodeFlags(t, filepath.Join(src, "swapfile"), nocow) // while empty
	rtest.OK(t, os.WriteFile(filepath.Join(src, "swapfile"), contents, 0o600))
	repo := repository.TestRepository(t)
	sn, node := exactBackup(t, repo, src)
	sn.ProgramVersion = "restic 0.20.0" + data.BackOtterBuild + ".4"

	for _, test := range []struct {
		name  string
		there bool // a copy without C is there already
		opts  Options
	}{
		{"new", false, Options{}}, // the control
		{"overwrite", true, Options{}},
		{"exact", true, Options{Exact: true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			dst := filepath.Join(mnt, test.name)
			rtest.OK(t, os.Mkdir(dst, 0o755))
			path := filepath.Join(dst, "swapfile")
			if test.there {
				rtest.OK(t, os.WriteFile(path, contents, 0o600))
			}

			res := NewRestorer(repo, sn, test.opts)
			res.TargetNode = node
			var reported []string
			res.Warn = func(msg string) { reported = append(reported, msg) }
			res.Error = func(location string, err error) error {
				reported = append(reported, location+": "+err.Error())
				return nil
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			_, err := res.RestoreTo(ctx, dst)
			rtest.OK(t, err)

			flags, ok := inodeFlags(path)
			rtest.Assert(t, ok, "no inode flags")
			if flags&nocow == 0 && len(reported) == 0 {
				t.Errorf("no-copy-on-write (C) not restored, and nothing reported: flags %#x", flags)
			}
		})
	}
}

// In a snapshot from BackOtter a node without inode flags had none (S7): an
// --exact restore clears those the target has, here nodump on a file and
// noatime on a directory, which their owner may set.
func TestRestoreExactClearsInodeFlags(t *testing.T) {
	const fsNodumpFl, fsNoatimeFl = 0x40, 0x80
	tmp := rtest.TempDir(t)
	src := filepath.Join(tmp, "src")
	rtest.OK(t, os.MkdirAll(filepath.Join(src, "d"), 0o755))
	rtest.OK(t, os.WriteFile(filepath.Join(src, "f"), []byte("f"), 0o644))
	repo := repository.TestRepository(t)
	sn, node := exactBackup(t, repo, src)
	sn.ProgramVersion = "restic 0.20.0" + data.BackOtterBuild + ".4"

	dst := filepath.Join(tmp, "dst")
	restore := func() {
		res := NewRestorer(repo, sn, Options{Exact: true})
		res.TargetNode = node
		exactRestoreWith(t, res, dst)
	}
	restore()

	set := map[string]uint32{"f": fsNodumpFl, "d": fsNoatimeFl}
	for name, flag := range set {
		f, err := os.Open(filepath.Join(dst, name))
		rtest.OK(t, err)
		flags, err := unix.IoctlGetUint32(int(f.Fd()), unix.FS_IOC_GETFLAGS)
		if err == nil {
			err = unix.IoctlSetPointerInt(int(f.Fd()), unix.FS_IOC_SETFLAGS, int(flags|flag))
		}
		rtest.OK(t, f.Close())
		if err != nil {
			t.Skipf("can't set inode flags here: %v", err)
		}
		flags, ok := inodeFlags(filepath.Join(dst, name))
		rtest.Assert(t, ok && flags&flag != 0, "%v: flag %#x not set: %#x", name, flag, flags)
	}

	restore()
	for name, flag := range set {
		flags, ok := inodeFlags(filepath.Join(dst, name))
		rtest.Assert(t, ok, "%v: no inode flags", name)
		if flags&flag != 0 {
			t.Errorf("%v keeps flag %#x, which its node hasn't got: flags %#x", name, flag, flags)
		}
	}
}
