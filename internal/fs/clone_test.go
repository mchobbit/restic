//go:build !windows

package fs

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	rtest "github.com/restic/restic/internal/test"
	"golang.org/x/sys/unix"
)

// cloneTemps lists the entries of dir that look like CloneFile's temporary
// files, but for those in keep.
func cloneTemps(t *testing.T, dir string, keep ...string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	rtest.OK(t, err)
	var temps []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".bko-exact-") && !slices.Contains(keep, e.Name()) {
			temps = append(temps, e.Name())
		}
	}
	return temps
}

// unchecked is a check of a clone (CloneFile) that takes any.
func unchecked(string) error { return nil }

// assertFile checks that path holds data, and is still the file before was.
func assertFile(t *testing.T, path, data string, before os.FileInfo, what string) {
	t.Helper()
	got, err := os.ReadFile(path)
	rtest.OK(t, err)
	rtest.Equals(t, data, string(got), what)
	fi, err := os.Lstat(path)
	rtest.OK(t, err)
	rtest.Assert(t, os.SameFile(before, fi), "%v: %v replaced", what, path)
}

// A file is never cloned onto itself, or onto another of its names.
func TestCloneFileNeverOntoItsSource(t *testing.T) {
	dir := rtest.TempDir(t)
	f, g := filepath.Join(dir, "f"), filepath.Join(dir, "g")
	rtest.OK(t, os.WriteFile(f, []byte("snapshot 12345"), 0o644))
	rtest.OK(t, os.Link(f, g))
	before, err := os.Lstat(f)
	rtest.OK(t, err)
	for _, dst := range []string{f, g} {
		err := CloneFile(f, dst, 14, unchecked)
		rtest.Assert(t, err != nil, "%v: cloned onto its source", dst)
		assertFile(t, dst, "snapshot 12345", before, dst)
	}
	rtest.Equals(t, []string(nil), cloneTemps(t, dir))
}

// A source of another size, none, or one that isn't a regular file (a FIFO,
// opened without waiting for a writer) leaves the destination as it was.
func TestCloneFileUntouched(t *testing.T) {
	dir := rtest.TempDir(t)
	src, dst, fifo := filepath.Join(dir, "src"), filepath.Join(dir, "dst"), filepath.Join(dir, "fifo")
	rtest.OK(t, os.WriteFile(src, []byte("source"), 0o644))
	rtest.OK(t, os.WriteFile(dst, []byte("destination"), 0o644))
	rtest.OK(t, unix.Mkfifo(fifo, 0o600))
	before, err := os.Lstat(dst)
	rtest.OK(t, err)

	for _, test := range []struct {
		name     string
		src, dst string
		size     int64
	}{
		{"wrong size", src, dst, 5},
		{"no source", filepath.Join(dir, "missing"), dst, 6},
		{"a directory", dir, dst, 6},
		{"a FIFO", fifo, dst, 0},
	} {
		done := make(chan error, 1)
		go func() { done <- CloneFile(test.src, test.dst, test.size, unchecked) }()
		select {
		case err := <-done:
			rtest.Assert(t, err != nil, "%v: cloned", test.name)
		case <-time.After(10 * time.Second):
			t.Fatalf("%v: CloneFile blocks", test.name)
		}
		assertFile(t, dst, "destination", before, test.name)
	}
	rtest.Equals(t, []string(nil), cloneTemps(t, dir))
}

// reflinksWork tells whether dir's file system clones files (FICLONE).
func reflinksWork(t *testing.T, dir string) bool {
	t.Helper()
	src, dst := filepath.Join(dir, ".probe-src"), filepath.Join(dir, ".probe-dst")
	rtest.OK(t, os.WriteFile(src, []byte("probe"), 0o600))
	defer func() { _ = os.Remove(src); _ = os.Remove(dst) }()
	return CloneFile(src, dst, 5, unchecked) == nil
}

// A clone replaces the destination, whose other names keep the old file; a
// clone that fails (no reflinks: tmpfs, ext4, any system but Linux) leaves
// the destination as it was, contents and inode, for the restore to write
// only what differs.  Either way no temporary file is left, and an entry
// with the name of one is left alone.
func TestCloneFileReplacesOrLeaves(t *testing.T) {
	dir := rtest.TempDir(t)
	src, dst, other := filepath.Join(dir, "src"), filepath.Join(dir, "dst"), filepath.Join(dir, "other")
	decoy := filepath.Join(dir, ".bko-exact-dst")
	rtest.OK(t, os.WriteFile(src, []byte("source"), 0o644))
	rtest.OK(t, os.WriteFile(dst, []byte("destination"), 0o644))
	rtest.OK(t, os.WriteFile(decoy, []byte("decoy"), 0o644))
	rtest.OK(t, os.Link(dst, other))
	before, err := os.Lstat(dst)
	rtest.OK(t, err)
	reflinks := reflinksWork(t, dir)

	err = CloneFile(src, dst, 6, unchecked)
	if reflinks {
		rtest.OK(t, err)
		data, err := os.ReadFile(dst)
		rtest.OK(t, err)
		rtest.Equals(t, "source", string(data))
	} else {
		rtest.Assert(t, err != nil, "cloned without reflinks")
		assertFile(t, dst, "destination", before, "no reflinks")
	}
	assertFile(t, other, "destination", before, "the other name")
	data, err := os.ReadFile(decoy)
	rtest.OK(t, err)
	rtest.Equals(t, "decoy", string(data), "an entry named as a temporary file")
	rtest.Equals(t, []string(nil), cloneTemps(t, dir, filepath.Base(decoy)))
}

// A clone that isn't what it should be, by the check it is given to, leaves
// the destination as it was, and no temporary file.
func TestCloneFileChecked(t *testing.T) {
	dir := rtest.TempDir(t)
	if !reflinksWork(t, dir) {
		t.Skip("no reflinks here")
	}
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	rtest.OK(t, os.WriteFile(src, []byte("source"), 0o644))
	rtest.OK(t, os.WriteFile(dst, []byte("destination"), 0o644))
	before, err := os.Lstat(dst)
	rtest.OK(t, err)

	wrong := errors.New("wrong contents")
	err = CloneFile(src, dst, 6, func(clone string) error {
		data, err := os.ReadFile(clone)
		rtest.OK(t, err)
		rtest.Equals(t, "source", string(data))
		assertFile(t, dst, "destination", before, "while checked")
		return wrong
	})
	rtest.Assert(t, errors.Is(err, wrong), "not the check's error: %v", err)
	assertFile(t, dst, "destination", before, "after the check")
	rtest.Equals(t, []string(nil), cloneTemps(t, dir))
}

// A file with other names gets a name of its own: a clone of it where the
// file system clones, else nothing (removed).  The other names keep the old
// file, contents and all.  An entry with the name of a temporary file (the
// fixed .bko-exact-NAME of 0.19.1+backotter.7) is left alone.
func TestBreakHardLink(t *testing.T) {
	dir := rtest.TempDir(t)
	f, g := filepath.Join(dir, "f"), filepath.Join(dir, "g")
	decoy := filepath.Join(dir, ".bko-exact-f")
	rtest.OK(t, os.WriteFile(f, []byte("shared"), 0o640))
	rtest.OK(t, os.Link(f, g))
	rtest.OK(t, os.WriteFile(decoy, []byte("decoy, longer than f"), 0o644))

	cloned, err := BreakHardLink(f)
	rtest.OK(t, err)
	rtest.Equals(t, reflinksWork(t, dir), cloned)
	gi, err := os.Lstat(g)
	rtest.OK(t, err)
	rtest.Equals(t, uint64(1), ExtendedStat(gi).Links, "g's links")
	data, err := os.ReadFile(g)
	rtest.OK(t, err)
	rtest.Equals(t, "shared", string(data))
	data, err = os.ReadFile(decoy)
	rtest.OK(t, err)
	rtest.Equals(t, "decoy, longer than f", string(data), "an entry named as a temporary file")
	rtest.Equals(t, []string(nil), cloneTemps(t, dir, filepath.Base(decoy)))

	fi, err := os.Lstat(f)
	if !cloned {
		rtest.Assert(t, errors.Is(err, os.ErrNotExist), "f not removed: %v", err)
		return
	}
	rtest.OK(t, err)
	rtest.Assert(t, !os.SameFile(fi, gi), "f is still g")
	data, err = os.ReadFile(f)
	rtest.OK(t, err)
	rtest.Equals(t, "shared", string(data))
}

// A file whose name is as long as a name can be breaks too: the temporary
// file's name doesn't grow with it.
func TestBreakHardLinkLongName(t *testing.T) {
	dir := rtest.TempDir(t)
	f, g := filepath.Join(dir, strings.Repeat("n", 255)), filepath.Join(dir, "g")
	rtest.OK(t, os.WriteFile(f, []byte("shared"), 0o640))
	rtest.OK(t, os.Link(f, g))
	cloned, err := BreakHardLink(f)
	rtest.OK(t, err)
	rtest.Equals(t, reflinksWork(t, dir), cloned)
	rtest.Equals(t, []string(nil), cloneTemps(t, dir))
}

// A clone that fails and can't remove its temporary file says so, naming
// it (TempFileLeftError), and leaves the destination as it was; so does
// BreakHardLink, which then doesn't remove the name either.
func TestCloneTempFileLeft(t *testing.T) {
	dir := rtest.TempDir(t)
	reflinks := reflinksWork(t, dir)
	defer func(orig func(string) error) { removeTemp = orig }(removeTemp)
	removeTemp = func(string) error { return unix.EBUSY }
	dst, other := filepath.Join(dir, "dst"), filepath.Join(dir, "other")
	rtest.OK(t, os.WriteFile(dst, []byte("destination"), 0o644))
	rtest.OK(t, os.Link(dst, other))
	before, err := os.Lstat(dst)
	rtest.OK(t, err)

	src, err := os.Open(dst)
	rtest.OK(t, err)
	rtest.OK(t, src.Close()) // a clone from it fails
	err = cloneOver(src, dst, unchecked)
	var left *TempFileLeftError
	rtest.Assert(t, errors.As(err, &left), "no TempFileLeftError: %v", err)
	rtest.Assert(t, errors.Is(err, unix.EBUSY), "not the removal's error: %v", err)
	rtest.Equals(t, dir, filepath.Dir(left.Path))
	rtest.Assert(t, strings.Contains(err.Error(), left.Path), "the error doesn't name %v: %v", left.Path, err)
	rtest.Equals(t, []string{filepath.Base(left.Path)}, cloneTemps(t, dir))
	assertFile(t, dst, "destination", before, "dst")
	rtest.OK(t, os.Remove(left.Path))

	if !cloneSupported || reflinks {
		return
	}
	_, err = BreakHardLink(dst)
	rtest.Assert(t, errors.As(err, &left), "BreakHardLink: no TempFileLeftError: %v", err)
	assertFile(t, dst, "destination", before, "BreakHardLink's dst")
	rtest.OK(t, os.Remove(left.Path))
}
