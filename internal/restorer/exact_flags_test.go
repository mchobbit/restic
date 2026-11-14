//go:build linux || freebsd || netbsd || openbsd || dragonfly

package restorer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/repository"
	rtest "github.com/restic/restic/internal/test"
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

// --delete never clears flags, under --exact too: a name the snapshot
// hasn't got of an immutable file stays, with an error, though the restore
// broke the hard link of another of its names, which lost them only for
// that.
func TestRestoreExactDeleteKeepsFlagged(t *testing.T) {
	repo := repository.TestRepository(t)
	sn, _ := saveSnapshot(t, repo, Snapshot{Nodes: map[string]Node{"f": File{Data: "snapshot"}}}, noopGetGenericAttributes)
	sn.ProgramVersion = "restic 0.19.1" + data.BackOtterBuild + ".10"
	tmp := rtest.TempDir(t)
	dst, outside := filepath.Join(tmp, "dst"), filepath.Join(tmp, "outside")
	f, x := filepath.Join(dst, "f"), filepath.Join(dst, "x")
	t.Cleanup(func() { clearImmutable(outside); clearImmutable(f) })
	rtest.OK(t, os.Mkdir(dst, 0o755))
	rtest.OK(t, os.WriteFile(outside, []byte("outside"), 0o644))
	rtest.OK(t, os.Link(outside, f))
	rtest.OK(t, os.Link(outside, x))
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
	rtest.Equals(t, []string{string(filepath.Separator)}, errs)
	rtest.Assert(t, sameFile(outside, x), "x removed or replaced")
	rtest.Assert(t, isImmutable(t, x), "x lost its flags")
	got, err := os.ReadFile(f)
	rtest.OK(t, err)
	rtest.Equals(t, "snapshot", string(got))
}
