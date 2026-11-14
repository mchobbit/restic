package fs

import (
	"errors"
	"os"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/debug"
	"golang.org/x/sys/unix"
)

// ClearRestrictingFlags clears immutable and append-only (i, a) on the
// regular file or directory at path, which would keep a restore from
// rewriting, replacing or changing it, before the restorer touches a file
// it finds in its way, leaving the other flags as they are; the late flags
// pass gives the file its node's.  Through FS_IOC_FSSETXATTR, which leaves
// btrfs's btrfs.compression property alone (FS_IOC_SETFLAGS rewrites it),
// or FS_IOC_SETFLAGS where the file system has no FS_IOC_FSSETXATTR.
// Symlinks and special files have no flags; nothing there, or no such
// flags, is nothing to do.  A failure (not root) is only logged: what the
// restorer does next to the file fails and says why.  It returns putBack,
// which sets the flags it cleared again on what is at path then, for a
// restore that leaves the file as it was after all; for one that removes
// the name, ClearRestrictingFlagsHeld puts them back on the file itself.
// As in rustic-bko.
func ClearRestrictingFlags(path string) (putBack func() error) {
	typ, cleared, err := clearRestrictingFlags(path)
	if err != nil {
		debug.Log("restricting flags of %v not cleared: %v", path, err)
	}
	if cleared == 0 {
		return noPutBack
	}
	return func() error { return putBackRestrictingFlags(path, typ, cleared) }
}

// clearRestrictingFlags is ClearRestrictingFlags, returning the type of
// what is at path and the flags it cleared.
func clearRestrictingFlags(path string) (data.NodeType, uint32, error) {
	fd, typ, err := openRestricting(path)
	if fd < 0 {
		return typ, 0, err
	}
	defer func() { _ = unix.Close(fd) }()
	cleared, err := clearRestrictingWith(path, fdRestrictingFlagOps(fd))
	return typ, cleared, err
}

// clearRestrictingFlagsHeld is ClearRestrictingFlagsHeld: the descriptor
// clearRestrictingFlags opens for the flags stays open, for putBack.
func clearRestrictingFlagsHeld(path string) (putBack func() error) {
	fd, _, err := openRestricting(path)
	if fd < 0 {
		if err != nil {
			debug.Log("restricting flags of %v not cleared: %v", path, err)
		}
		return noPutBack
	}
	cleared, err := clearRestrictingWith(path, fdRestrictingFlagOps(fd))
	if err != nil {
		debug.Log("restricting flags of %v not cleared: %v", path, err)
	}
	if cleared == 0 {
		_ = unix.Close(fd)
		return noPutBack
	}
	return func() error {
		defer func() { _ = unix.Close(fd) }()
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			return &os.PathError{Op: "fstat", Path: path, Err: err}
		}
		if st.Nlink == 0 {
			return nil // no name is left to keep them
		}
		return putBackRestrictingWith(path, fdRestrictingFlagOps(fd), cleared)
	}
}

// openRestricting opens the regular file or directory at path for its flags
// (openForFlags), and returns its type.  Nothing there, or another type of
// file, which has no flags, is -1 and no error.
func openRestricting(path string) (int, data.NodeType, error) {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return -1, "", nil
		}
		return -1, "", err
	}
	var typ data.NodeType
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		typ = data.NodeTypeFile
	case unix.S_IFDIR:
		typ = data.NodeTypeDir
	default:
		return -1, "", nil
	}
	fd, err := openForFlags(path, typ, nil)
	if err != nil {
		return -1, typ, err
	}
	return fd, typ, nil
}

// putBackRestrictingFlags sets the restricting flags cleared, which
// clearRestrictingFlags cleared, again on the file of type typ at path.
func putBackRestrictingFlags(path string, typ data.NodeType, cleared uint32) error {
	fd, err := openForFlags(path, typ, nil)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	return putBackRestrictingWith(path, fdRestrictingFlagOps(fd), cleared)
}

// fdRestrictingFlagOps are the restrictingFlagOps of the file open as fd.
func fdRestrictingFlagOps(fd int) restrictingFlagOps {
	changeXflags := func(change func(xflags uint32) uint32) error {
		var fsx fsxattr
		if err := ioctlFsxattr(fd, fsIOCFSGetXattr, &fsx); err != nil {
			return err
		}
		fsx.xflags = change(fsx.xflags)
		return ioctlFsxattr(fd, fsIOCFSSetXattr, &fsx)
	}
	return restrictingFlagOps{
		get: func() (uint32, error) { return unix.IoctlGetUint32(fd, unix.FS_IOC_GETFLAGS) },
		set: func(f uint32) error { return unix.IoctlSetPointerInt(fd, unix.FS_IOC_SETFLAGS, int(f)) },
		clearXflags: func(xflags uint32) error {
			return changeXflags(func(x uint32) uint32 { return x &^ xflags })
		},
		addXflags: func(xflags uint32) error {
			return changeXflags(func(x uint32) uint32 { return x | xflags })
		},
	}
}

// restrictingFlagOps are the calls clearRestrictingWith makes on a file.
type restrictingFlagOps struct {
	get         func() (uint32, error) // FS_IOC_GETFLAGS
	set         func(uint32) error     // FS_IOC_SETFLAGS
	clearXflags func(uint32) error     // FS_IOC_FSGETXATTR, then FS_IOC_FSSETXATTR without these fsx_xflags
	addXflags   func(uint32) error     // the same, with these fsx_xflags
}

// clearRestrictingWith clears immutable and append-only of the file at
// path, through ops: by its fsx_xflags, then by its flags where the file
// system has no FS_IOC_FSSETXATTR, or where that left either set.  On
// Ubuntu 24.04's OpenZFS (2.2) FS_IOC_FSSETXATTR cleared immutable alone
// and left append-only, as if it took fsx_xflags for FS_IOC_GETFLAGS's
// flags, in which FS_XFLAG_APPEND is FS_IMMUTABLE_FL; a restore over an
// append-only file failed there (ubuntu24, round 15).  OpenZFS 2.3.9 clears
// both.  It returns those of the two the file had, which it cleared (none
// after an error).  As in rustic-bko.
func clearRestrictingWith(path string, ops restrictingFlagOps) (uint32, error) {
	current, err := ops.get()
	if err != nil {
		return 0, &os.PathError{Op: "FS_IOC_GETFLAGS", Path: path, Err: err}
	}
	had := current & fsImmutableAppend
	if had == 0 {
		return 0, nil
	}
	err = ops.clearXflags(fsXflagImmutable | fsXflagAppend)
	switch {
	case err == nil:
		current, err = ops.get()
		if err != nil {
			return 0, &os.PathError{Op: "FS_IOC_GETFLAGS", Path: path, Err: err}
		}
		if current&fsImmutableAppend == 0 {
			return had, nil
		}
	case !unsupportedErr(err):
		return 0, &os.PathError{Op: "FS_IOC_FSSETXATTR", Path: path, Err: err}
	}
	if err := ops.set(current &^ fsImmutableAppend); err != nil {
		return 0, &os.PathError{Op: "FS_IOC_SETFLAGS", Path: path, Err: err}
	}
	return had, nil
}

// putBackRestrictingWith sets cleared, the restricting flags
// clearRestrictingWith cleared, again on the file at path, through ops: by
// its fsx_xflags, which leave btrfs's compression property alone, then by
// its flags where the file system has no FS_IOC_FSSETXATTR, or where that
// didn't give the file exactly its flags and those (OpenZFS 2.2, which
// takes fsx_xflags for FS_IOC_GETFLAGS's flags).
func putBackRestrictingWith(path string, ops restrictingFlagOps, cleared uint32) error {
	current, err := ops.get()
	if err != nil {
		return &os.PathError{Op: "FS_IOC_GETFLAGS", Path: path, Err: err}
	}
	want := current | cleared&fsImmutableAppend
	if want == current {
		return nil
	}
	var xflags uint32
	if cleared&fsImmutableFl != 0 {
		xflags |= fsXflagImmutable
	}
	if cleared&fsAppendFl != 0 {
		xflags |= fsXflagAppend
	}
	err = ops.addXflags(xflags)
	switch {
	case err == nil:
		if now, err := ops.get(); err == nil && now == want {
			return nil
		}
	case !unsupportedErr(err):
		return &os.PathError{Op: "FS_IOC_FSSETXATTR", Path: path, Err: err}
	}
	if err := ops.set(want); err != nil {
		return &os.PathError{Op: "FS_IOC_SETFLAGS", Path: path, Err: err}
	}
	return nil
}
