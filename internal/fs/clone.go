package fs

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/restic/restic/internal/debug"
	"github.com/restic/restic/internal/errors"
)

// errCloneUnsupported is CloneFile's error where cloneSupported is false.
var errCloneUnsupported = errors.New("reflinks not supported on this system")

// cloneTempPattern is the pattern of the temporary files clones are made in
// (os.CreateTemp): a name no entry has when it is made, short enough for
// any directory, whatever the name of the file cloned.
const cloneTempPattern = ".bko-exact-*"

// CloneFile gives dst, a regular file or none, the whole contents of the
// regular file src, sharing its extents (Linux's FICLONE), where the file
// system can: restore --clone-from.  src must hold size bytes, and not be
// dst itself (by another name either).  The clone is made in a new
// temporary file in dst's directory and renamed over dst (cloneOver), once
// check, given its path, finds nothing wrong: src may hold anything, or
// change at any time, but nothing else writes to the clone.  So a clone
// that fails leaves dst as it was, contents, inode and all; where the
// system can't clone at all, nothing is touched.  A dst with
// other names loses that name only: they keep the old file.  The clone's
// metadata is a new file's; the restorer sets it after.  As in rustic-bko
// (exact::clone_file).
func CloneFile(src, dst string, size int64, check func(clone string) error) error {
	if !cloneSupported {
		return &os.PathError{Op: "clone", Path: dst, Err: errCloneUnsupported}
	}
	s, sfi, err := openRegular(src)
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	if sfi.Size() != size {
		return fmt.Errorf("%v isn't a regular file of %d bytes", src, size)
	}
	if dfi, err := Lstat(dst); err == nil && os.SameFile(sfi, dfi) {
		return fmt.Errorf("%v is %v itself", src, dst)
	}
	return cloneOver(s, dst, check)
}

// BreakHardLink gives the existing regular file path, which has other names,
// a file of its own, so that no write to it reaches them: a clone of it
// (cloneOver: a temporary file in the same directory, renamed over it),
// which writes nothing and keeps sharing its extents, or, where the file
// system can't clone, nothing: path is removed, for the restore to write
// whole.  The other names keep the old file.  It tells whether path is a
// clone.  The clone's metadata is a new file's; the restorer sets the
// node's after.  A clone that failed and left its temporary file
// (TempFileLeftError) is an error, and path stays as it is.  As in
// rustic-bko (exact::break_link).
func BreakHardLink(path string) (cloned bool, err error) {
	if cloneSupported {
		err := func() error {
			f, _, err := openRegular(path)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
			return cloneOver(f, path, func(string) error { return nil })
		}()
		if err == nil {
			return true, nil
		}
		var left *TempFileLeftError
		if errors.As(err, &left) {
			return false, err
		}
		debug.Log("%v not cloned, to be removed: %v", path, err)
	}
	return false, Remove(path)
}

// openRegular opens the regular file at path for reading, following no
// symbolic link and not waiting on a FIFO (O_NONBLOCK, BackOtter's rule
// S11), and checks with fstat that it is one.  O_NONBLOCK stays set: the
// file is only cloned from, never read.
func openRegular(path string) (*os.File, os.FileInfo, error) {
	f, err := OpenFile(path, O_RDONLY|O_NOFOLLOW|O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = fmt.Errorf("%v isn't a regular file", path)
	}
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}

// TempFileLeftError is a clone's temporary file that couldn't be removed
// after the clone failed: it is left in the target, under Path.
type TempFileLeftError struct {
	Path string
	Err  error
}

func (e *TempFileLeftError) Error() string {
	return fmt.Sprintf("temporary file %v left behind: %v", e.Path, e.Err)
}

func (e *TempFileLeftError) Unwrap() error { return e.Err }

// removeTemp is os.Remove, for cloneOver's temporary file, replaced by tests.
var removeTemp = os.Remove

// cloneOver clones src into a new temporary file in dst's directory, made
// with O_EXCL (os.CreateTemp, which tries other names while one is taken),
// and renames it over dst, once check, given the temporary file's path,
// finds nothing wrong with it.  Whatever fails, the temporary file, which
// nothing else made, is removed, and dst is as it was; one that can't be
// removed is a TempFileLeftError among the errors, naming it.
func cloneOver(src *os.File, dst string, check func(clone string) error) (err error) {
	tmp, err := os.CreateTemp(fixpath(filepath.Dir(dst)), cloneTempPattern)
	if err != nil {
		return err
	}
	defer func() {
		if err == nil {
			return
		}
		if rerr := removeTemp(tmp.Name()); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			err = errors.Join(err, &TempFileLeftError{Path: tmp.Name(), Err: rerr})
		}
	}()
	err = cloneContents(tmp, src)
	err = errors.Join(err, tmp.Close())
	if err != nil {
		return err
	}
	if err = check(tmp.Name()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), fixpath(dst))
}
