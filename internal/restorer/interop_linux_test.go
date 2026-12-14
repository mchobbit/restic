package restorer

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/repository"
	rtest "github.com/restic/restic/internal/test"
	"golang.org/x/sys/unix"
)

// In a snapshot of rustic-bko's a node without linux.inode_flags had none
// (data.Snapshot.FromBackOtter), and rustic-bko's restore takes off those the
// file at the target has.  restic's --exact must do the same: here nodump, on
// a file and on a directory, which their owner may set.
func TestRestoreRusticSnapshotRemovesAbsentFlags(t *testing.T) {
	const fsNodumpFl = 0x40 // FS_NODUMP_FL, chattr's d
	repo := repository.TestRepository(t)
	sn, _ := saveSnapshot(t, repo, Snapshot{Nodes: map[string]Node{
		"cafile": File{Data: "ca"},
		"sub":    Dir{Nodes: map[string]Node{"f": File{Data: "f"}}},
	}}, noopGetGenericAttributes)
	sn.ProgramVersion = "rustic v0.12.0" + data.BackOtterBuild + ".4"

	dst := rtest.TempDir(t)
	restore := func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_, err := NewRestorer(repo, sn, Options{Exact: true}).RestoreTo(ctx, dst)
		rtest.OK(t, err)
	}
	restore()

	names := []string{"cafile", "sub"}
	for _, name := range names {
		f, err := os.Open(filepath.Join(dst, name))
		rtest.OK(t, err)
		flags, err := unix.IoctlGetUint32(int(f.Fd()), unix.FS_IOC_GETFLAGS)
		if err == nil {
			err = unix.IoctlSetPointerInt(int(f.Fd()), unix.FS_IOC_SETFLAGS, int(flags|fsNodumpFl))
		}
		rtest.OK(t, f.Close())
		if err != nil {
			t.Skipf("can't set inode flags here: %v", err)
		}
		flags, ok := inodeFlags(filepath.Join(dst, name))
		rtest.Assert(t, ok && flags&fsNodumpFl != 0, "%v: nodump not set: %#x", name, flags)
	}

	restore()
	for _, name := range names {
		flags, ok := inodeFlags(filepath.Join(dst, name))
		rtest.Assert(t, ok, "%v: no inode flags", name)
		if flags&fsNodumpFl != 0 {
			t.Errorf("%v keeps nodump, which its node hasn't got: flags %#x", name, flags)
		}
	}
}
