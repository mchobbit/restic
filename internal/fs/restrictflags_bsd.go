//go:build freebsd || netbsd || openbsd || dragonfly

package fs

import (
	"errors"
	"fmt"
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
// putBack, which sets the flags it cleared again on what is at path then,
// for a restore that leaves the file as it was after all; for one that
// removes the name, ClearRestrictingFlagsHeld puts them back on the file
// itself.  As in rustic-bko.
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

// clearRestrictingFlagsHeld is ClearRestrictingFlagsHeld: the regular file
// or directory at path is opened, and its flags cleared and set again with
// fchflags(2) through the descriptor.  A symbolic link, which can't be
// opened, or a file that can't be (not root, mode 0), is cleared by path
// (clearRestrictingFlagsByPath).
func clearRestrictingFlagsHeld(path string) (putBack func() error) {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return ClearRestrictingFlags(path) // which logs what isn't ENOENT
	}
	if uint32(st.Flags)&restrictingFlags == 0 {
		return noPutBack
	}
	if typ := st.Mode & unix.S_IFMT; typ != unix.S_IFREG && typ != unix.S_IFDIR {
		return clearRestrictingFlagsByPath(path)
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		debug.Log("%v not held for its restricting flags: %v", path, err)
		return clearRestrictingFlagsByPath(path)
	}
	held := false
	defer func() {
		if !held {
			_ = unix.Close(fd)
		}
	}()
	if err := unix.Fstat(fd, &st); err != nil {
		debug.Log("%v not held for its restricting flags: %v", path, err)
		return clearRestrictingFlagsByPath(path)
	}
	if typ := st.Mode & unix.S_IFMT; typ != unix.S_IFREG && typ != unix.S_IFDIR {
		return clearRestrictingFlagsByPath(path) // replaced since
	}
	flags := uint32(st.Flags)
	cleared := flags & restrictingFlags
	if cleared == 0 {
		return noPutBack
	}
	if err := unix.Fchflags(fd, int(flags&^restrictingFlags)); err != nil {
		debug.Log("restricting flags of %v not cleared: %v", path, err)
		return noPutBack
	}
	held = true
	return func() error {
		defer func() { _ = unix.Close(fd) }()
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			return &os.PathError{Op: "fstat", Path: path, Err: err}
		}
		if st.Nlink == 0 {
			return nil // no name is left to keep them
		}
		if err := unix.Fchflags(fd, int(uint32(st.Flags)|cleared)); err != nil {
			return &os.PathError{Op: "fchflags", Path: path, Err: err}
		}
		return nil
	}
}

// clearRestrictingFlagsByPath is ClearRestrictingFlags for what
// clearRestrictingFlagsHeld can't hold.  Its putBack goes by path, which
// the restore has removed by then unless the removal failed: nothing there
// is nothing to do for a file with no other names.  One with other names
// that lost its flags here can't be reached through them, and putBack says
// so.
func clearRestrictingFlagsByPath(path string) (putBack func() error) {
	var st unix.Stat_t
	linked := unix.Lstat(path, &st) == nil && st.Nlink > 1
	byPath := ClearRestrictingFlags(path)
	return func() error {
		err := byPath()
		if !errors.Is(err, unix.ENOENT) {
			return err
		}
		if !linked {
			return nil // gone, and no other names to keep them
		}
		return fmt.Errorf("%v not held open: its %d other names may have lost its restricting flags %#x",
			path, uint64(st.Nlink)-1, uint32(st.Flags)&restrictingFlags)
	}
}
