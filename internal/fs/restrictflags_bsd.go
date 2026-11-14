//go:build freebsd || netbsd || openbsd || dragonfly

package fs

import (
	"errors"
	"os"

	"github.com/restic/restic/internal/debug"
	"golang.org/x/sys/unix"
)

// ClearRestrictingFlags clears the flags of the file at path (not following
// a symlink) that would keep a restore from rewriting, replacing or
// changing it, before the restorer touches a file it finds in its way:
// immutable, append-only and undeletable (schg, uchg, sappnd, uappnd, and
// sunlnk, uunlnk where the system has them), and on FreeBSD ZFS's DOS
// read-only (urdonly).  The others stay as they are; the late flags pass
// gives the file its node's.  Nothing there, or no such flags, is nothing
// to do.  A failure (a securelevel above 0, not root) is only logged: what
// the restorer does next to the file fails and says why.  It returns
// putBack, which sets the flags it cleared again, for a restore that leaves
// the file as it was after all (a hard link it couldn't break).  As in
// rustic-bko.
func ClearRestrictingFlags(path string) (putBack func() error) {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		if !errors.Is(err, unix.ENOENT) {
			debug.Log("restricting flags of %v: %v", path, err)
		}
		return noPutBack
	}
	flags := uint32(st.Flags)
	cleared := flags & restrictingFlags
	if cleared == 0 {
		return noPutBack
	}
	symlink := st.Mode&unix.S_IFMT == unix.S_IFLNK
	if err := setFlagsOf(path, symlink, flags&^restrictingFlags); err != nil {
		debug.Log("restricting flags of %v not cleared: %v", path, err)
		return noPutBack
	}
	return func() error {
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err != nil {
			return &os.PathError{Op: "lstat", Path: path, Err: err}
		}
		return setFlagsOf(path, symlink, uint32(st.Flags)|cleared)
	}
}

// setFlagsOf gives the file at path, a symlink or not, flags.
func setFlagsOf(path string, symlink bool, flags uint32) error {
	if symlink {
		return lchflags(path, flags)
	}
	if err := unix.Chflags(path, int(flags)); err != nil {
		return &os.PathError{Op: "chflags", Path: path, Err: err}
	}
	return nil
}
