//go:build freebsd || netbsd || openbsd || dragonfly

package restorer

import (
	"errors"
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

// ufImmutable is uchg (UF_IMMUTABLE), sfImmutable schg (SF_IMMUTABLE): the
// same bits on every BSD.
const (
	ufImmutable = 0x2
	sfImmutable = 0x20000
)

// Under --exact a symbolic link that is kept (to the same target) loses
// its restricting flags before its metadata is set, as any other entry,
// and gets its node's back last: one with uchg whose times differ is
// fixed in place, with no error.  Where a symlink takes no flags (FreeBSD's
// ZFS), the test is skipped.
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
	// FreeBSD's ZFS takes no flags on a symlink (EOPNOTSUPP)
	if out, err := exec.Command("chflags", "-h", "uchg", link).CombinedOutput(); err != nil {
		t.Skipf("no uchg on a symlink here: %v: %s", err, out)
	}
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

// A symbolic link with uchg whose target differs from its node's is
// replaced, with --exact and without: its flags come off by path (it can't
// be held open), and putting them back finds nothing there, which is
// nothing to do, not an error.  The new link gets its node's (uchg).
// Where a symlink takes no flags (FreeBSD's ZFS), the test is skipped.
func TestRestoreExactReplacedSymlinkFlags(t *testing.T) {
	if _, err := exec.LookPath("chflags"); err != nil {
		t.Skip("no chflags")
	}
	tmp := rtest.TempDir(t)
	src := filepath.Join(tmp, "src")
	var links []string
	t.Cleanup(func() {
		for _, path := range links {
			_ = exec.Command("chflags", "-h", "nouchg", path).Run()
		}
	})
	uchg := func(path string) {
		t.Helper()
		links = append(links, path)
		if out, err := exec.Command("chflags", "-h", "uchg", path).CombinedOutput(); err != nil {
			// FreeBSD's ZFS takes no flags on a symlink (EOPNOTSUPP)
			t.Skipf("no uchg on a symlink here: %v: %s", err, out)
		}
	}
	rtest.OK(t, os.Mkdir(src, 0o755))
	rtest.OK(t, os.Symlink("t", filepath.Join(src, "l")))
	uchg(filepath.Join(src, "l"))
	repo := repository.TestRepository(t)
	sn, node := exactBackup(t, repo, src)
	sn.ProgramVersion = "restic 0.19.1" + data.BackOtterBuild + ".10"

	for _, exact := range []bool{true, false} {
		t.Run(map[bool]string{true: "exact", false: "plain"}[exact], func(t *testing.T) {
			dst := filepath.Join(tmp, map[bool]string{true: "exact", false: "plain"}[exact])
			l := filepath.Join(dst, "l")
			rtest.OK(t, os.Mkdir(dst, 0o755))
			rtest.OK(t, os.Symlink("other", l))
			uchg(l)

			res := NewRestorer(repo, sn, Options{Exact: exact})
			res.TargetNode = node
			exactRestoreWith(t, res, dst)
			got, err := os.Readlink(l)
			rtest.OK(t, err)
			rtest.Equals(t, "t", got)
			var st unix.Stat_t
			rtest.OK(t, unix.Lstat(l, &st))
			rtest.Assert(t, uint32(st.Flags)&ufImmutable != 0, "uchg not set: %#x", st.Flags)
		})
	}
}

// setImmutable makes the file at path immutable: uchg, or schg where the
// file system takes no uchg (FreeBSD's ZFS, which takes only the system
// flags), skipping the test where neither can be set.
func setImmutable(t *testing.T, path string) {
	t.Helper()
	var st unix.Stat_t
	rtest.OK(t, unix.Lstat(path, &st))
	err := unix.Chflags(path, int(uint32(st.Flags)|ufImmutable))
	if errors.Is(err, unix.EOPNOTSUPP) {
		err = unix.Chflags(path, int(uint32(st.Flags)|sfImmutable))
	}
	if err != nil {
		t.Skipf("can't make %v immutable: %v", path, err)
	}
}

// clearImmutable clears uchg and schg on the file at path, if it has them.
func clearImmutable(path string) {
	var st unix.Stat_t
	if unix.Lstat(path, &st) == nil && uint32(st.Flags)&(ufImmutable|sfImmutable) != 0 {
		_ = unix.Chflags(path, int(uint32(st.Flags)&^(ufImmutable|sfImmutable)))
	}
}

// isImmutable tells whether the file at path has uchg or schg.
func isImmutable(t *testing.T, path string) bool {
	t.Helper()
	var st unix.Stat_t
	rtest.OK(t, unix.Lstat(path, &st))
	return uint32(st.Flags)&(ufImmutable|sfImmutable) != 0
}
