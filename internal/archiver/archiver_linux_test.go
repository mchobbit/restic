//go:build linux

package archiver

import (
	"context"
	"os"
	"os/signal"
	"testing"
	"time"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/fs"
	rtest "github.com/restic/restic/internal/test"
	"golang.org/x/sys/unix"
)

// BackOtter: a file unchanged against the parent is not opened for its
// contents, so the open for its inode flags is the only one.  When that one
// fails (a write lease, as knfsd and smbd take them, makes it EWOULDBLOCK),
// the node must still have the flags, or the backup must say that it hasn't.
func TestArchiverFlagsUnderWriteLease(t *testing.T) {
	const nodump, noatime = 0x40, 0x80 // FS_NODUMP_FL (d), FS_NOATIME_FL (A)
	tempdir, repo := prepareTempdirRepoSrc(t, TestDir{"g": TestFile{Content: "data"}})
	back := rtest.Chdir(t, tempdir)
	defer back()

	f, err := os.Open("g")
	rtest.OK(t, err)
	flags, err := unix.IoctlGetUint32(int(f.Fd()), unix.FS_IOC_GETFLAGS)
	if err == nil {
		err = unix.IoctlSetPointerInt(int(f.Fd()), unix.FS_IOC_SETFLAGS, int(flags|nodump|noatime))
	}
	rtest.OK(t, f.Close())
	if err != nil {
		t.Skipf("can't set inode flags here: %v", err)
	}

	var reported []string
	backup := func(parent *data.Snapshot) (*data.Snapshot, *data.Node, *Summary) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		arch := New(repo, fs.NewLocal(), Options{})
		arch.Error = func(item string, err error) error {
			reported = append(reported, item+": "+err.Error())
			return nil
		}
		arch.Warn = func(msg string) { reported = append(reported, msg) }
		sn, _, summary, err := arch.Snapshot(ctx, []string{"g"}, SnapshotOptions{Time: time.Now(), ParentSnapshot: parent})
		rtest.OK(t, err)
		tree, err := data.LoadTree(ctx, repo, *sn.Tree)
		rtest.OK(t, err)
		finder := data.NewTreeFinder(tree)
		defer finder.Close()
		node, err := finder.Find("g")
		rtest.OK(t, err)
		rtest.Assert(t, node != nil, "no node for g")
		return sn, node, summary
	}
	parent, node, _ := backup(nil)
	want, ok, err := node.FileFlags(data.TypeLinuxInodeFlags)
	rtest.OK(t, err)
	rtest.Assert(t, ok && want&(nodump|noatime) == nodump|noatime, "first backup's flags %#x", want)

	// The control: unchanged and not leased, it keeps them.
	_, node, summary := backup(parent)
	rtest.Equals(t, uint(1), summary.Files.Unchanged)
	got, _, err := node.FileFlags(data.TypeLinuxInodeFlags)
	rtest.OK(t, err)
	rtest.Equals(t, want, got)

	// A write lease, given up when the kernel asks for it, as its holders do.
	holder, err := os.OpenFile("g", os.O_RDWR, 0)
	rtest.OK(t, err)
	defer func() { _ = holder.Close() }()
	fd := holder.Fd()
	sigio := make(chan os.Signal, 1)
	signal.Notify(sigio, unix.SIGIO)
	defer signal.Stop(sigio)
	if _, err := unix.FcntlInt(fd, unix.F_SETLEASE, unix.F_WRLCK); err != nil {
		t.Skipf("no write lease here: %v", err)
	}
	done := make(chan struct{})
	released := make(chan struct{})
	go func() {
		defer close(released)
		select {
		case <-sigio:
		case <-done:
		}
		_, _ = unix.FcntlInt(fd, unix.F_SETLEASE, unix.F_UNLCK)
	}()
	defer func() {
		close(done)
		<-released
	}()

	_, node, summary = backup(parent)
	rtest.Equals(t, uint(1), summary.Files.Unchanged)
	got, _, err = node.FileFlags(data.TypeLinuxInodeFlags)
	rtest.OK(t, err)
	if got != want && len(reported) == 0 {
		t.Errorf("unchanged file under a write lease: flags %#x in the node, want %#x, and nothing reported", got, want)
	}
}
