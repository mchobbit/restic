//go:build linux || freebsd || netbsd || openbsd || dragonfly

package restorer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/repository"
	rtest "github.com/restic/restic/internal/test"
	restoreui "github.com/restic/restic/internal/ui/restore"
	"golang.org/x/sys/unix"
)

// Under --exact a file whose contents and metadata match keeps its
// restricting flags (immutable), and so its change time: they come off only
// for what the restore changes.  A hard-linked file whose names are the
// snapshot's too, and an immutable directory whose entries match.
func TestRestoreExactKeptImmutable(t *testing.T) {
	tmp := rtest.TempDir(t)
	src, dst := filepath.Join(tmp, "src"), filepath.Join(tmp, "dst")
	names := []string{"imm", "a", "b", "d"}
	t.Cleanup(func() {
		for _, dir := range []string{src, dst} {
			for _, name := range names {
				clearImmutable(filepath.Join(dir, name))
			}
		}
	})
	rtest.OK(t, os.MkdirAll(filepath.Join(src, "d"), 0o755))
	rtest.OK(t, os.WriteFile(filepath.Join(src, "imm"), []byte("immutable"), 0o644))
	rtest.OK(t, os.WriteFile(filepath.Join(src, "a"), []byte("linked"), 0o644))
	rtest.OK(t, os.Link(filepath.Join(src, "a"), filepath.Join(src, "b")))
	rtest.OK(t, os.WriteFile(filepath.Join(src, "d", "x"), []byte("in d"), 0o644))
	old := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	for _, name := range []string{"imm", "a", "d/x", "d", "."} {
		rtest.OK(t, os.Chtimes(filepath.Join(src, name), old.Add(-time.Hour), old))
	}
	setImmutable(t, filepath.Join(src, "imm"))
	setImmutable(t, filepath.Join(src, "a"))
	setImmutable(t, filepath.Join(src, "d"))
	repo := repository.TestRepository(t)
	sn, node := exactBackup(t, repo, src)
	sn.ProgramVersion = "restic 0.19.1" + data.BackOtterBuild + ".9"

	keepAtimes := readsKeepAtimes(t, tmp)
	var before []string
	for i := 0; i < 2; i++ {
		if i == 1 {
			before = inodes(t, dst)
		}
		res := NewRestorer(repo, sn, Options{Exact: true})
		res.TargetNode = node
		exactRestoreWith(t, res, dst)
		for _, name := range names {
			rtest.Assert(t, isImmutable(t, filepath.Join(dst, name)), "restore %d: %v not immutable", i, name)
		}
	}
	after := inodes(t, dst)
	if !keepAtimes {
		t.Log("reads move atimes here: comparing inodes alone")
		before, after = withoutChangeTimes(before), withoutChangeTimes(after)
	}
	rtest.Equals(t, strings.Join(before, "\n"), strings.Join(after, "\n"), "an exact restore again")
}

// Under --exact a file whose hard link can't be broken gets back the
// restricting flags that came off for the break: they are its other names'
// too, which keep them.
func TestRestoreExactUnbrokenLinkKeepsFlags(t *testing.T) {
	defer func(orig func(string) (bool, error)) { breakHardLink = orig }(breakHardLink)
	breakHardLink = func(path string) (bool, error) {
		return false, &os.PathError{Op: "unlink", Path: path, Err: os.ErrPermission}
	}
	repo := repository.TestRepository(t)
	sn, _ := saveSnapshot(t, repo, Snapshot{Nodes: map[string]Node{"f": File{Data: "snapshot"}}}, noopGetGenericAttributes)
	// one from BackOtter: f had no flags, and so loses those it has
	sn.ProgramVersion = "restic 0.19.1" + data.BackOtterBuild + ".9"
	tmp := rtest.TempDir(t)
	dst, outside := filepath.Join(tmp, "dst"), filepath.Join(tmp, "outside")
	t.Cleanup(func() { clearImmutable(outside) })
	rtest.OK(t, os.Mkdir(dst, 0o755))
	rtest.OK(t, os.WriteFile(outside, []byte("outside"), 0o644))
	rtest.OK(t, os.Link(outside, filepath.Join(dst, "f")))
	setImmutable(t, outside)

	res := NewRestorer(repo, sn, Options{Exact: true})
	var errs []string
	res.Error = func(location string, err error) error {
		errs = append(errs, location)
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := res.RestoreTo(ctx, dst)
	rtest.OK(t, err)
	rtest.Equals(t, []string{string(filepath.Separator) + "f"}, errs)
	rtest.Assert(t, isImmutable(t, outside), "the outside name lost its flags")
	got, err := os.ReadFile(outside)
	rtest.OK(t, err)
	rtest.Equals(t, "outside", string(got))
}

// A restore over a file that has a name outside the target and is immutable
// replaces it, with --exact (breaking its hard link) and without (the file
// restorer replaces a file with other names): the outside name keeps the
// file, its contents and its flags, and the target's name gets a new file,
// with the node's contents and flags (here none: a snapshot from
// BackOtter, whose node has none).
func TestRestoreExactOutsideNameKeepsFlags(t *testing.T) {
	repo := repository.TestRepository(t)
	sn, _ := saveSnapshot(t, repo, Snapshot{Nodes: map[string]Node{"f": File{Data: "snapshot"}}}, noopGetGenericAttributes)
	sn.ProgramVersion = "restic 0.19.1" + data.BackOtterBuild + ".10"
	for _, exact := range []bool{true, false} {
		t.Run(map[bool]string{true: "exact", false: "plain"}[exact], func(t *testing.T) {
			tmp := rtest.TempDir(t)
			dst, outside := filepath.Join(tmp, "dst"), filepath.Join(tmp, "outside")
			f := filepath.Join(dst, "f")
			t.Cleanup(func() { clearImmutable(outside); clearImmutable(f) })
			rtest.OK(t, os.Mkdir(dst, 0o755))
			rtest.OK(t, os.WriteFile(outside, []byte("outside"), 0o644))
			rtest.OK(t, os.Link(outside, f))
			setImmutable(t, outside)

			exactRestoreWith(t, NewRestorer(repo, sn, Options{Exact: exact}), dst)
			rtest.Assert(t, isImmutable(t, outside), "the outside name lost its flags")
			got, err := os.ReadFile(outside)
			rtest.OK(t, err)
			rtest.Equals(t, "outside", string(got))
			rtest.Assert(t, !sameFile(outside, f), "f still the outside file")
			rtest.Assert(t, !isImmutable(t, f), "f has flags its node hasn't got")
			got, err = os.ReadFile(f)
			rtest.OK(t, err)
			rtest.Equals(t, "snapshot", string(got))
		})
	}
}

// Under --exact, --delete removes a name the snapshot hasn't got of an
// immutable file whose hard link the restore broke: the flags were the
// restore's to manage, and go back on the name outside the target, which
// keeps the file.
func TestRestoreExactDeleteReplacedLink(t *testing.T) {
	repo := repository.TestRepository(t)
	sn, _ := saveSnapshot(t, repo, Snapshot{Nodes: map[string]Node{"f": File{Data: "snapshot"}}}, noopGetGenericAttributes)
	sn.ProgramVersion = "restic 0.19.1" + data.BackOtterBuild + ".10"
	tmp := rtest.TempDir(t)
	dst, outside := filepath.Join(tmp, "dst"), filepath.Join(tmp, "outside")
	f, x := filepath.Join(dst, "f"), filepath.Join(dst, "x")
	t.Cleanup(func() { clearImmutableTree(tmp) })
	rtest.OK(t, os.Mkdir(dst, 0o755))
	rtest.OK(t, os.WriteFile(outside, []byte("outside"), 0o644))
	rtest.OK(t, os.Link(outside, f))
	rtest.OK(t, os.Link(outside, x))
	setImmutable(t, outside)

	res := NewRestorer(repo, sn, Options{Exact: true})
	errs := collectErrors(res)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := res.RestoreTo(ctx, dst)
	rtest.OK(t, err)
	rtest.Equals(t, []string(nil), *errs)
	_, err = os.Lstat(x)
	rtest.Assert(t, errors.Is(err, os.ErrNotExist), "x not removed: %v", err)
	rtest.Assert(t, isImmutable(t, outside), "the outside name lost its flags")
	got, err := os.ReadFile(outside)
	rtest.OK(t, err)
	rtest.Equals(t, "outside", string(got))
	got, err = os.ReadFile(f)
	rtest.OK(t, err)
	rtest.Equals(t, "snapshot", string(got))
}

// restoreModes are a restore without --delete, with it, and with --exact.
var restoreModes = []struct {
	name string
	opts Options
}{
	{"plain", Options{}},
	{"delete", Options{Delete: true}},
	{"exact", Options{Exact: true}},
}

// --delete (plain or with --exact) removes the names the snapshot hasn't
// got of a file a name of which the restore replaced, though the file is
// immutable, and its name outside the target keeps the file and its flags.
// The directories they were in (rescue/ and d/, immutable) get their mode
// and flags.  rescue/ has a, b, c and d, all one file; the snapshot has
// only a and b, a new file.  d/ has f and x, one file; the snapshot has
// only f.
func TestRestoreExactDeleteReplacedSiblings(t *testing.T) {
	tmp := rtest.TempDir(t)
	t.Cleanup(func() { clearImmutableTree(tmp) })
	src := filepath.Join(tmp, "src")
	mkdirMode(t, filepath.Join(src, "rescue"), 0o750)
	mkdirMode(t, filepath.Join(src, "d"), 0o750)
	rtest.OK(t, os.WriteFile(filepath.Join(src, "rescue", "a"), []byte("new"), 0o644))
	rtest.OK(t, os.Link(filepath.Join(src, "rescue", "a"), filepath.Join(src, "rescue", "b")))
	rtest.OK(t, os.WriteFile(filepath.Join(src, "d", "f"), []byte("f new"), 0o644))
	for _, name := range []string{"rescue/a", "rescue", "d"} {
		setImmutable(t, filepath.Join(src, name))
	}
	repo := repository.TestRepository(t)
	sn, node := exactBackup(t, repo, src)
	sn.ProgramVersion = "restic 0.19.1" + data.BackOtterBuild + ".10"

	for _, mode := range restoreModes[1:] {
		t.Run(mode.name, func(t *testing.T) {
			dst, outside := filepath.Join(tmp, mode.name), filepath.Join(tmp, mode.name+"-outside")
			rescue, d := filepath.Join(dst, "rescue"), filepath.Join(dst, "d")
			mkdirMode(t, rescue, 0o755)
			mkdirMode(t, d, 0o755)
			rtest.OK(t, os.WriteFile(outside, []byte("old"), 0o644))
			for _, name := range []string{"a", "b", "c", "d"} {
				rtest.OK(t, os.Link(outside, filepath.Join(rescue, name)))
			}
			rtest.OK(t, os.WriteFile(filepath.Join(d, "f"), []byte("f old"), 0o644))
			rtest.OK(t, os.Link(filepath.Join(d, "f"), filepath.Join(d, "x")))
			for _, path := range []string{outside, filepath.Join(d, "f"), rescue, d} {
				setImmutable(t, path)
			}

			res := NewRestorer(repo, sn, mode.opts)
			res.TargetNode = node
			errs := collectErrors(res)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			_, err := res.RestoreTo(ctx, dst)
			rtest.OK(t, err)
			rtest.Equals(t, []string(nil), *errs)

			for _, name := range []string{"rescue/c", "rescue/d", "d/x"} {
				_, err := os.Lstat(filepath.Join(dst, name))
				rtest.Assert(t, errors.Is(err, os.ErrNotExist), "%v not removed: %v", name, err)
			}
			a, b := filepath.Join(rescue, "a"), filepath.Join(rescue, "b")
			rtest.Assert(t, sameFile(a, b), "a and b not one file")
			rtest.Assert(t, !sameFile(a, outside), "a still the outside file")
			rtest.Assert(t, isImmutable(t, a), "a not immutable")
			got, err := os.ReadFile(a)
			rtest.OK(t, err)
			rtest.Equals(t, "new", string(got))
			got, err = os.ReadFile(filepath.Join(d, "f"))
			rtest.OK(t, err)
			rtest.Equals(t, "f new", string(got))
			rtest.Assert(t, isImmutable(t, outside), "the outside name lost its flags")
			got, err = os.ReadFile(outside)
			rtest.OK(t, err)
			rtest.Equals(t, "old", string(got))
			for _, dir := range []string{rescue, d} {
				checkDir(t, dir, 0o750)
			}
		})
	}
}

// --delete (plain or with --exact) leaves an entry the snapshot hasn't got
// that is immutable on its own, the restore having touched no other name
// of it, with an error, but removes the directory's other such entries, and
// the directory (immutable) still gets its mode and flags.
func TestRestoreExactDeleteImmutableDir(t *testing.T) {
	tmp := rtest.TempDir(t)
	t.Cleanup(func() { clearImmutableTree(tmp) })
	src := filepath.Join(tmp, "src")
	mkdirMode(t, filepath.Join(src, "d"), 0o750)
	rtest.OK(t, os.WriteFile(filepath.Join(src, "d", "k"), []byte("kept"), 0o644))
	setImmutable(t, filepath.Join(src, "d"))
	repo := repository.TestRepository(t)
	sn, node := exactBackup(t, repo, src)
	sn.ProgramVersion = "restic 0.19.1" + data.BackOtterBuild + ".10"

	for _, mode := range restoreModes[1:] {
		t.Run(mode.name, func(t *testing.T) {
			dst := filepath.Join(tmp, mode.name)
			d := filepath.Join(dst, "d")
			mkdirMode(t, d, 0o755)
			for _, name := range []string{"k", "own", "stale1", "stale2"} {
				rtest.OK(t, os.WriteFile(filepath.Join(d, name), []byte(name), 0o644))
			}
			setImmutable(t, filepath.Join(d, "own"))
			setImmutable(t, d)

			res := NewRestorer(repo, sn, mode.opts)
			res.TargetNode = node
			errs := collectErrors(res)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			_, err := res.RestoreTo(ctx, dst)
			rtest.OK(t, err)
			sep := string(filepath.Separator)
			rtest.Assert(t, len(*errs) == 1 && strings.HasPrefix((*errs)[0], sep+"d"+sep+"own: "), "errors %v", *errs)

			rtest.Assert(t, isImmutable(t, filepath.Join(d, "own")), "own lost its flags")
			for _, name := range []string{"stale1", "stale2"} {
				_, err := os.Lstat(filepath.Join(d, name))
				rtest.Assert(t, errors.Is(err, os.ErrNotExist), "%v not removed: %v", name, err)
			}
			got, err := os.ReadFile(filepath.Join(d, "k"))
			rtest.OK(t, err)
			rtest.Equals(t, "kept", string(got))
			checkDir(t, d, 0o750)
		})
	}
}

// A restore makes entries in an existing immutable directory (a new file,
// a hard link of it, a symbolic link, a FIFO and a subdirectory), without
// --delete, with it and with --exact, and the directory gets its mode and
// its flags back.
func TestRestoreExactEntriesInImmutableDir(t *testing.T) {
	tmp := rtest.TempDir(t)
	t.Cleanup(func() { clearImmutableTree(tmp) })
	src := filepath.Join(tmp, "src")
	sd := filepath.Join(src, "d")
	mkdirMode(t, filepath.Join(sd, "sub"), 0o755)
	rtest.OK(t, os.Chmod(sd, 0o750))
	rtest.OK(t, os.WriteFile(filepath.Join(sd, "kept"), []byte("kept"), 0o644))
	rtest.OK(t, os.WriteFile(filepath.Join(sd, "new"), []byte("new"), 0o644))
	rtest.OK(t, os.Link(filepath.Join(sd, "new"), filepath.Join(sd, "h")))
	rtest.OK(t, os.Symlink("new", filepath.Join(sd, "l")))
	rtest.OK(t, unix.Mkfifo(filepath.Join(sd, "p"), 0o600))
	rtest.OK(t, os.WriteFile(filepath.Join(sd, "sub", "f"), []byte("in sub"), 0o644))
	setImmutable(t, sd)
	repo := repository.TestRepository(t)
	sn, node := exactBackup(t, repo, src)
	sn.ProgramVersion = "restic 0.19.1" + data.BackOtterBuild + ".10"

	for _, mode := range restoreModes {
		t.Run(mode.name, func(t *testing.T) {
			dst := filepath.Join(tmp, mode.name)
			d := filepath.Join(dst, "d")
			mkdirMode(t, d, 0o755)
			rtest.OK(t, os.WriteFile(filepath.Join(d, "kept"), []byte("kept"), 0o644))
			rtest.OK(t, os.WriteFile(filepath.Join(d, "stale"), []byte("stale"), 0o644))
			setImmutable(t, d)

			res := NewRestorer(repo, sn, mode.opts)
			res.TargetNode = node
			exactRestoreWith(t, res, dst)

			rtest.Assert(t, sameFile(filepath.Join(d, "new"), filepath.Join(d, "h")), "h not a link of new")
			got, err := os.ReadFile(filepath.Join(d, "h"))
			rtest.OK(t, err)
			rtest.Equals(t, "new", string(got))
			got, err = os.ReadFile(filepath.Join(d, "sub", "f"))
			rtest.OK(t, err)
			rtest.Equals(t, "in sub", string(got))
			link, err := os.Readlink(filepath.Join(d, "l"))
			rtest.OK(t, err)
			rtest.Equals(t, "new", link)
			fi, err := os.Lstat(filepath.Join(d, "p"))
			rtest.OK(t, err)
			rtest.Assert(t, fi.Mode()&os.ModeNamedPipe != 0, "p is %v, not a FIFO", fi.Mode())
			_, err = os.Lstat(filepath.Join(d, "stale"))
			removed := errors.Is(err, os.ErrNotExist)
			rtest.Assert(t, removed == (mode.opts.Delete || mode.opts.Exact), "stale removed %v: %v", removed, err)
			checkDir(t, d, 0o750)
		})
	}
}

// collectErrors makes res's errors a list, of their locations and
// messages, which the restore goes on past.
func collectErrors(res *Restorer) *[]string {
	var errs []string
	res.Error = func(location string, err error) error {
		errs = append(errs, location+": "+err.Error())
		return nil
	}
	return &errs
}

// mkdirMode makes the directory dir, and those above it, with mode perm.
func mkdirMode(t *testing.T, dir string, perm os.FileMode) {
	t.Helper()
	rtest.OK(t, os.MkdirAll(dir, 0o755))
	rtest.OK(t, os.Chmod(dir, perm))
}

// checkDir checks that the directory dir has mode perm and is immutable.
func checkDir(t *testing.T, dir string, perm os.FileMode) {
	t.Helper()
	fi, err := os.Lstat(dir)
	rtest.OK(t, err)
	rtest.Equals(t, perm, fi.Mode().Perm(), "mode of %v", dir)
	rtest.Assert(t, isImmutable(t, dir), "%v not immutable", dir)
}

// clearImmutableTree clears the immutable flag of every regular file and
// directory at or below dir (opening a FIFO would block).
func clearImmutableTree(dir string) {
	_ = filepath.Walk(dir, func(path string, fi os.FileInfo, err error) error {
		if err == nil && (fi.Mode().IsRegular() || fi.IsDir()) {
			clearImmutable(path)
		}
		return nil
	})
}

// --delete (plain or with --exact) removes the names the snapshot hasn't
// got of an immutable file that the second pass replaces (with a symbolic
// link, or with a later name of a hard-linked file), in a directory left
// before the replaced name (a/) and after it (zz/): the second pass leaves
// a/ before it reaches z/.  The name outside the target keeps the file and
// its flags.  The snapshot has a/k, z/a and zz/k; the target has a/b, z/a
// and zz/b, one immutable file.
func TestRestoreDeleteNamesOfSecondPassReplaced(t *testing.T) {
	for _, test := range []struct {
		name     string
		replaced string // the name in z/ the second pass replaces
		// src makes the entries of the snapshot outside a/ and zz/.
		src   func(t *testing.T, src string)
		check func(t *testing.T, dst string)
	}{
		{
			name:     "symlink",
			replaced: "z/a",
			src: func(t *testing.T, src string) {
				rtest.OK(t, os.Symlink("t", filepath.Join(src, "z", "a")))
			},
			check: func(t *testing.T, dst string) {
				link, err := os.Readlink(filepath.Join(dst, "z", "a"))
				rtest.OK(t, err)
				rtest.Equals(t, "t", link)
			},
		},
		{
			name:     "hardlink",
			replaced: "z/second",
			src: func(t *testing.T, src string) {
				mkdirMode(t, filepath.Join(src, "m"), 0o755)
				first := filepath.Join(src, "m", "first")
				rtest.OK(t, os.WriteFile(first, []byte("new"), 0o644))
				rtest.OK(t, os.Link(first, filepath.Join(src, "z", "second")))
			},
			check: func(t *testing.T, dst string) {
				first, second := filepath.Join(dst, "m", "first"), filepath.Join(dst, "z", "second")
				rtest.Assert(t, sameFile(first, second), "second not a link of first")
				got, err := os.ReadFile(second)
				rtest.OK(t, err)
				rtest.Equals(t, "new", string(got))
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tmp := rtest.TempDir(t)
			t.Cleanup(func() { clearImmutableTree(tmp) })
			src := filepath.Join(tmp, "src")
			for _, dir := range []string{"a", "z", "zz"} {
				mkdirMode(t, filepath.Join(src, dir), 0o755)
			}
			rtest.OK(t, os.WriteFile(filepath.Join(src, "a", "k"), []byte("k"), 0o644))
			rtest.OK(t, os.WriteFile(filepath.Join(src, "zz", "k"), []byte("k"), 0o644))
			test.src(t, src)
			repo := repository.TestRepository(t)
			sn, node := exactBackup(t, repo, src)
			sn.ProgramVersion = "restic 0.19.1" + data.BackOtterBuild + ".10"

			for _, mode := range restoreModes[1:] {
				t.Run(mode.name, func(t *testing.T) {
					dst, outside := filepath.Join(tmp, mode.name), filepath.Join(tmp, mode.name+"-outside")
					siblings := linkedInTarget(t, dst, outside, test.replaced)

					res := NewRestorer(repo, sn, mode.opts)
					res.TargetNode = node
					errs := collectErrors(res)
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					_, err := res.RestoreTo(ctx, dst)
					rtest.OK(t, err)
					rtest.Equals(t, []string(nil), *errs)

					for _, name := range siblings {
						_, err := os.Lstat(filepath.Join(dst, name))
						rtest.Assert(t, errors.Is(err, os.ErrNotExist), "%v not removed: %v", name, err)
					}
					test.check(t, dst)
					rtest.Assert(t, isImmutable(t, outside), "the outside name lost its flags")
					got, err := os.ReadFile(outside)
					rtest.OK(t, err)
					rtest.Equals(t, "old", string(got))
				})
			}

			// --dry-run removes nothing, and leaves the flags alone.
			t.Run("dry-run", func(t *testing.T) {
				dst, outside := filepath.Join(tmp, "dry"), filepath.Join(tmp, "dry-outside")
				names := append(linkedInTarget(t, dst, outside, test.replaced), test.replaced)
				res := NewRestorer(repo, sn, Options{Delete: true, DryRun: true})
				res.TargetNode = node
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				_, err := res.RestoreTo(ctx, dst)
				rtest.OK(t, err)
				for _, name := range names {
					rtest.Assert(t, sameFile(outside, filepath.Join(dst, name)), "%v removed or replaced", name)
				}
				rtest.Assert(t, isImmutable(t, outside), "the file lost its flags")
			})
		})
	}
}

// linkedInTarget makes the target dst for TestRestoreDeleteNamesOfSecondPassReplaced:
// a/k and zz/k, and the file outside, immutable, with the names a/b, zz/b
// and replaced too.  It returns the names the snapshot hasn't got.
func linkedInTarget(t *testing.T, dst, outside, replaced string) []string {
	t.Helper()
	for _, dir := range []string{"a", "z", "zz"} {
		mkdirMode(t, filepath.Join(dst, dir), 0o755)
	}
	rtest.OK(t, os.WriteFile(filepath.Join(dst, "a", "k"), []byte("k"), 0o644))
	rtest.OK(t, os.WriteFile(filepath.Join(dst, "zz", "k"), []byte("k"), 0o644))
	rtest.OK(t, os.WriteFile(outside, []byte("old"), 0o644))
	siblings := []string{"a/b", "zz/b"}
	for _, name := range append(siblings, replaced) {
		rtest.OK(t, os.Link(outside, filepath.Join(dst, name)))
	}
	setImmutable(t, outside)
	return siblings
}

// deletionPrinter records the items a restore reports deleted.
type deletionPrinter struct {
	printerMock
	mu      sync.Mutex
	deleted []string
}

func (p *deletionPrinter) CompleteItem(action restoreui.ItemAction, item string, _ uint64) {
	if action != restoreui.ActionDeleted {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.deleted = append(p.deleted, item)
}

// --delete that fails partway through an unexpected directory, at an entry
// immutable on its own, reports as deleted what went before the failure,
// and only that.
func TestRestoreDeletePartlyRemoved(t *testing.T) {
	repo := repository.TestRepository(t)
	sn, _ := saveSnapshot(t, repo, Snapshot{Nodes: map[string]Node{"k": File{Data: "k"}}}, noopGetGenericAttributes)
	sn.ProgramVersion = "restic 0.19.1" + data.BackOtterBuild + ".10"
	dst := rtest.TempDir(t)
	t.Cleanup(func() { clearImmutableTree(dst) })
	u := filepath.Join(dst, "u")
	mkdirMode(t, filepath.Join(u, "sub"), 0o755)
	for _, name := range []string{"k", "u/a", "u/own", "u/sub/b"} {
		rtest.OK(t, os.WriteFile(filepath.Join(dst, name), []byte(name), 0o644))
	}
	setImmutable(t, filepath.Join(u, "own"))

	printer := &deletionPrinter{}
	res := NewRestorer(repo, sn, Options{Delete: true, Progress: restoreui.NewProgress(printer, 0)})
	errs := collectErrors(res)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := res.RestoreTo(ctx, dst)
	rtest.OK(t, err)
	sep := string(filepath.Separator)
	rtest.Assert(t, len(*errs) == 1 && strings.HasPrefix((*errs)[0], sep+"u: "), "errors %v", *errs)

	sort.Strings(printer.deleted)
	want := []string{filepath.Join(u, "a"), filepath.Join(u, "sub"), filepath.Join(u, "sub", "b")}
	rtest.Equals(t, want, printer.deleted)
	rtest.Assert(t, isImmutable(t, filepath.Join(u, "own")), "own lost its flags")
}
