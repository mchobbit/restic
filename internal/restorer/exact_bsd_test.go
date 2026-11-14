//go:build freebsd || netbsd || openbsd || dragonfly

package restorer

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/repository"
	rtest "github.com/restic/restic/internal/test"
	"golang.org/x/sys/unix"
)

// ufImmutable is uchg (UF_IMMUTABLE), the same bit on every BSD.
const ufImmutable = 0x2

// Under --exact a symbolic link that is kept (to the same target) loses
// its restricting flags before its metadata is set, as any other entry,
// and gets its node's back last: one with uchg whose times differ is
// fixed in place, with no error.
func TestRestoreExactKeptSymlinkFlags(t *testing.T) {
	if _, err := exec.LookPath("chflags"); err != nil {
		t.Skip("no chflags")
	}
	tmp := rtest.TempDir(t)
	src, dst := filepath.Join(tmp, "src"), filepath.Join(tmp, "dst")
	link, kept := filepath.Join(src, "l"), filepath.Join(dst, "l")
	chflags := func(flags, path string) {
		t.Helper()
		out, err := exec.Command("chflags", "-h", flags, path).CombinedOutput()
		rtest.Assert(t, err == nil, "chflags %v %v: %v: %s", flags, path, err, out)
	}
	t.Cleanup(func() {
		for _, path := range []string{link, kept} {
			_ = exec.Command("chflags", "-h", "nouchg", path).Run()
		}
	})
	lutimes := func(path string, when time.Time) {
		t.Helper()
		tv := unix.NsecToTimeval(when.UnixNano())
		rtest.OK(t, unix.Lutimes(path, []unix.Timeval{tv, tv}))
	}

	rtest.OK(t, os.Mkdir(src, 0o755))
	rtest.OK(t, os.Symlink("t", link))
	old := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	lutimes(link, old)
	chflags("uchg", link)
	repo := repository.TestRepository(t)
	sn, node := exactBackup(t, repo, src)
	sn.ProgramVersion = "restic 0.19.1" + data.BackOtterBuild + ".8"

	res := NewRestorer(repo, sn, Options{})
	res.TargetNode = node
	exactRestoreWith(t, res, dst)
	// its times changed since
	chflags("nouchg", kept)
	lutimes(kept, old.Add(time.Hour))
	chflags("uchg", kept)
	before, err := os.Lstat(kept)
	rtest.OK(t, err)

	res = NewRestorer(repo, sn, Options{Exact: true})
	res.TargetNode = node
	exactRestoreWith(t, res, dst)
	after, err := os.Lstat(kept)
	rtest.OK(t, err)
	rtest.Assert(t, os.SameFile(before, after), "the symlink replaced")
	rtest.Assert(t, after.ModTime().Equal(old), "mtime %v, not %v", after.ModTime(), old)
	var st unix.Stat_t
	rtest.OK(t, unix.Lstat(kept, &st))
	rtest.Assert(t, uint32(st.Flags)&ufImmutable != 0, "uchg not set back: %#x", st.Flags)
}
