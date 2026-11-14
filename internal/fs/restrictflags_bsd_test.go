//go:build freebsd || netbsd || openbsd || dragonfly

package fs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	rtest "github.com/restic/restic/internal/test"
	"golang.org/x/sys/unix"
)

// clearRestrictingFlagsByPath's putBack: a name still there gets its flags
// back; one gone with no other names needs none; one gone whose file has
// other names, which lost the flags with it, is an error saying so.
func TestClearRestrictingFlagsByPath(t *testing.T) {
	dir := rtest.TempDir(t)
	immutable := func(path string) bool {
		var st unix.Stat_t
		rtest.OK(t, unix.Lstat(path, &st))
		return uint32(st.Flags)&restrictingFlags != 0
	}
	// uchg, or schg where the file system takes no uchg (FreeBSD's ZFS)
	setImmutable := func(path string) {
		var st unix.Stat_t
		rtest.OK(t, unix.Lstat(path, &st))
		err := unix.Chflags(path, int(uint32(st.Flags)|0x2))
		if errors.Is(err, unix.EOPNOTSUPP) {
			err = unix.Chflags(path, int(uint32(st.Flags)|0x20000))
		}
		if err != nil {
			t.Skipf("can't make %v immutable: %v", path, err)
		}
	}
	t.Cleanup(func() {
		for _, name := range []string{"kept", "linked", "other"} {
			_ = unix.Chflags(filepath.Join(dir, name), 0)
		}
	})
	kept, single := filepath.Join(dir, "kept"), filepath.Join(dir, "single")
	linked, other := filepath.Join(dir, "linked"), filepath.Join(dir, "other")
	for _, path := range []string{kept, single, linked} {
		rtest.OK(t, os.WriteFile(path, []byte("x"), 0o644))
	}
	rtest.OK(t, os.Link(linked, other))
	for _, path := range []string{kept, single, linked} {
		setImmutable(path)
	}

	putBack := clearRestrictingFlagsByPath(kept)
	rtest.Assert(t, !immutable(kept), "kept's flags not cleared")
	rtest.OK(t, putBack())
	rtest.Assert(t, immutable(kept), "kept's flags not put back")

	putBack = clearRestrictingFlagsByPath(single)
	rtest.OK(t, os.Remove(single))
	rtest.OK(t, putBack())

	putBack = clearRestrictingFlagsByPath(linked)
	rtest.OK(t, os.Remove(linked))
	err := putBack()
	rtest.Assert(t, err != nil && strings.Contains(err.Error(), "its 1 other names may have lost"), "putBack: %v", err)
	rtest.Assert(t, !immutable(other), "other has the flags: nothing to report")
}
