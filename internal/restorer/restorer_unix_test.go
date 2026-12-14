//go:build !windows

package restorer

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/repository"
	rtest "github.com/restic/restic/internal/test"
)

func TestRestorerRestoreEmptyHardlinkedFields(t *testing.T) {
	repo := repository.TestRepository(t)

	sn, _ := saveSnapshot(t, repo, Snapshot{
		Nodes: map[string]Node{
			"dirtest": Dir{
				Nodes: map[string]Node{
					"file1": File{Links: 2, Inode: 1},
					"file2": File{Links: 2, Inode: 1},
				},
			},
		},
	}, noopGetGenericAttributes)

	res := NewRestorer(repo, sn, Options{})

	tempdir := rtest.TempDir(t)
	ctx := t.Context()

	_, err := res.RestoreTo(ctx, tempdir)
	rtest.OK(t, err)

	f1, err := os.Stat(filepath.Join(tempdir, "dirtest/file1"))
	rtest.OK(t, err)
	rtest.Equals(t, int64(0), f1.Size())
	s1, ok1 := f1.Sys().(*syscall.Stat_t)

	f2, err := os.Stat(filepath.Join(tempdir, "dirtest/file2"))
	rtest.OK(t, err)
	rtest.Equals(t, int64(0), f2.Size())
	s2, ok2 := f2.Sys().(*syscall.Stat_t)

	if ok1 && ok2 {
		rtest.Equals(t, s1.Ino, s2.Ino)
	}
}

func getBlockCount(t *testing.T, filename string) int64 {
	fi, err := os.Stat(filename)
	rtest.OK(t, err)
	st := fi.Sys().(*syscall.Stat_t)
	if st == nil {
		return -1
	}
	return st.Blocks
}

func TestRestorerProgressBar(t *testing.T) {
	testRestorerProgressBar(t, false)
}

func TestRestorerProgressBarDryRun(t *testing.T) {
	testRestorerProgressBar(t, true)
}

func testRestorerProgressBar(t *testing.T, dryRun bool) {
	repo := repository.TestRepository(t)

	sn, _ := saveSnapshot(t, repo, Snapshot{
		Nodes: map[string]Node{
			"dirtest": Dir{
				Nodes: map[string]Node{
					"file1": File{Links: 2, Inode: 1, Data: "foo"},
					"file2": File{Links: 2, Inode: 1, Data: "foo"},
				},
			},
			"file2": File{Links: 1, Inode: 2, Data: "example"},
		},
	}, noopGetGenericAttributes)

	progress := newTestProgress()
	res := NewRestorer(repo, sn, Options{Progress: progress, DryRun: dryRun})

	tempdir := rtest.TempDir(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	_, err := res.RestoreTo(ctx, tempdir)
	rtest.OK(t, err)

	rtest.Equals(t, progressState{
		FilesFinished:   4,
		FilesTotal:      4,
		FilesSkipped:    0,
		AllBytesWritten: 10,
		AllBytesTotal:   10,
		AllBytesSkipped: 0,
	}, progress.state())
}

func TestRestorePermissions(t *testing.T) {
	snapshot := Snapshot{
		Nodes: map[string]Node{
			"foo": File{Data: "content: foo\n", Mode: 0o600, ModTime: time.Now()},
		},
	}

	repo := repository.TestRepository(t)
	tempdir := filepath.Join(rtest.TempDir(t), "target")
	ctx := t.Context()

	sn, id := saveSnapshot(t, repo, snapshot, noopGetGenericAttributes)
	t.Logf("snapshot saved as %v", id.Str())

	res := NewRestorer(repo, sn, Options{})
	_, err := res.RestoreTo(ctx, tempdir)
	rtest.OK(t, err)

	for _, overwrite := range []OverwriteBehavior{OverwriteIfChanged, OverwriteAlways} {
		// tamper with permissions
		path := filepath.Join(tempdir, "foo")
		rtest.OK(t, os.Chmod(path, 0o700))

		res = NewRestorer(repo, sn, Options{Overwrite: overwrite})
		_, err := res.RestoreTo(ctx, tempdir)
		rtest.OK(t, err)
		fi, err := os.Stat(path)
		rtest.OK(t, err)
		rtest.Equals(t, fs.FileMode(0o600), fi.Mode().Perm(), "unexpected permissions")
	}
}

func TestRestorerOverwriteHardlinkedPartial(t *testing.T) {
	baseTime := time.Now().Add(-time.Hour)
	newTime := time.Now()

	parts := []string{"aaaa", "bbbb", "cccc", "dddd"}
	changed := []string{"aaaa", "bbbb", "XXXX", "dddd"}

	baseSnapshot := Snapshot{
		Nodes: map[string]Node{
			"foo": File{DataParts: parts, ModTime: baseTime},
		},
	}
	overwriteSnapshot := Snapshot{
		Nodes: map[string]Node{
			"foo": File{DataParts: changed, ModTime: newTime},
		},
	}

	repo := repository.TestRepository(t)
	tempdir := filepath.Join(rtest.TempDir(t), "target")
	ctx := t.Context()

	sn, _ := saveSnapshot(t, repo, baseSnapshot, noopGetGenericAttributes)
	_, err := NewRestorer(repo, sn, Options{}).RestoreTo(ctx, tempdir)
	rtest.OK(t, err)

	// add a second hard link to the restored file, like `cp -al` does
	target := filepath.Join(tempdir, "foo")
	linked := filepath.Join(rtest.TempDir(t), "linked")
	rtest.OK(t, os.Link(target, linked))

	sn, _ = saveSnapshot(t, repo, overwriteSnapshot, noopGetGenericAttributes)
	for _, overwrite := range []OverwriteBehavior{OverwriteIfChanged, OverwriteAlways} {
		_, err = NewRestorer(repo, sn, Options{Overwrite: overwrite}).RestoreTo(ctx, tempdir)
		rtest.OK(t, err)

		buf, err := os.ReadFile(target)
		rtest.OK(t, err)
		rtest.Equals(t, strings.Join(changed, ""), string(buf))

		// the other hard link must be left untouched
		buf, err = os.ReadFile(linked)
		rtest.OK(t, err)
		rtest.Equals(t, strings.Join(parts, ""), string(buf))

		// restore the old file content and link again for the next round
		rtest.OK(t, os.Remove(target))
		rtest.OK(t, os.Link(linked, target))
	}
}

// BackOtter: restoring over a hard-link group whose file was changed (a line
// appended, or bytes rewritten) gives each name the snapshot's contents.  A
// file with other links is replaced by a new one when it is written, so the
// blobs that still matched used to be left out of it: the group ended up
// with NULs, or empty.
// Upstream fixed this in 0.20.0 (#22086, tested above with a link from
// outside); this checks a group within the snapshot.
func TestRestorerOverwriteChangedHardlinks(t *testing.T) {
	const content = "linked\n"
	snapshot := Snapshot{
		Nodes: map[string]Node{
			"a": File{Data: content, Links: 3, Inode: 7},
			"b": File{Data: content, Links: 3, Inode: 7},
			"c": File{Data: content, Links: 3, Inode: 7},
		},
	}
	repo := repository.TestRepository(t)
	tempdir := filepath.Join(rtest.TempDir(t), "target")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sn, _ := saveSnapshot(t, repo, snapshot, noopGetGenericAttributes)

	for _, change := range []struct {
		name   string
		modify func(path string) error
	}{
		{"appended", func(path string) error {
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				return err
			}
			_, err = f.WriteString("more\n")
			return errors.Join(err, f.Close())
		}},
		{"rewritten", func(path string) error {
			return os.WriteFile(path, []byte("LINKED\n"), 0o644)
		}},
		{"unchanged", func(string) error { return nil }},
	} {
		for _, overwrite := range []OverwriteBehavior{OverwriteAlways, OverwriteIfChanged} {
			res := NewRestorer(repo, sn, Options{})
			_, err := res.RestoreTo(ctx, tempdir)
			rtest.OK(t, err)
			rtest.OK(t, change.modify(filepath.Join(tempdir, "b")))

			res = NewRestorer(repo, sn, Options{Overwrite: overwrite})
			_, err = res.RestoreTo(ctx, tempdir)
			rtest.OK(t, err)
			var ino uint64
			for _, name := range []string{"a", "b", "c"} {
				path := filepath.Join(tempdir, name)
				data, err := os.ReadFile(path)
				rtest.OK(t, err)
				what := fmt.Sprintf("%v, overwrite %v: %v", change.name, overwrite, name)
				rtest.Equals(t, content, string(data), what+": contents")
				fi, err := os.Lstat(path)
				rtest.OK(t, err)
				st := fi.Sys().(*syscall.Stat_t)
				if name == "a" {
					ino = uint64(st.Ino)
				}
				rtest.Equals(t, ino, uint64(st.Ino), what+": not linked to a")
			}
		}
	}
}

// The target of "ID:subfolder" gets an empty subfolder's metadata as it gets
// any other's (a new target; any one with --target-metadata or --exact), and
// --exact removes what an empty subfolder hasn't got.
func TestRestoreEmptySubfolderTarget(t *testing.T) {
	repo := repository.TestRepository(t)
	mtime := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	for _, sub := range []struct {
		name  string
		nodes map[string]Node
	}{
		{"with a file", map[string]Node{"f": File{Data: "f"}}}, // the control
		{"empty", map[string]Node{}},
	} {
		sn, _ := saveSnapshot(t, repo, Snapshot{Nodes: sub.nodes}, noopGetGenericAttributes)
		node := &data.Node{
			Name: "tmp", Type: data.NodeTypeDir, Mode: os.ModeDir | os.ModeSticky | 0o777,
			ModTime: mtime, UID: uint32(os.Getuid()), GID: uint32(os.Getgid()), Subtree: sn.Tree,
		}
		for _, test := range []struct {
			name   string
			opts   Options
			exists bool
		}{
			{"new target", Options{}, false},
			{"target-metadata", Options{TargetMetadata: true}, true},
			{"exact", Options{Exact: true}, true},
		} {
			t.Run(sub.name+"/"+test.name, func(t *testing.T) {
				dst := filepath.Join(rtest.TempDir(t), "dst")
				stale := filepath.Join(dst, "stale")
				if test.exists {
					rtest.OK(t, os.Mkdir(dst, 0o755))
				}
				if test.opts.Exact {
					rtest.OK(t, os.WriteFile(stale, []byte("stale"), 0o644))
				}

				res := NewRestorer(repo, sn, test.opts)
				res.TargetNode = node
				_, err := res.RestoreTo(context.TODO(), dst)
				rtest.OK(t, err)

				fi, err := os.Lstat(dst)
				rtest.OK(t, err)
				if fi.Mode() != node.Mode {
					t.Errorf("the target's mode is %v, want %v", fi.Mode(), node.Mode)
				}
				if !fi.ModTime().Equal(mtime) {
					t.Errorf("the target's mtime is %v, want %v", fi.ModTime().UTC(), mtime)
				}
				if _, err := os.Lstat(stale); test.opts.Exact && !errors.Is(err, os.ErrNotExist) {
					t.Errorf("--exact left a file the snapshot hasn't got: %v", err)
				}
			})
		}
	}
}

// Audit lead-4 (BackOtter restore audit, 2026-12-15): a symlink where the
// snapshot has a directory, in a directory the restore cannot write to, can't
// be removed.  The entries directly in it are refused, but ensureDir looks
// only at a path's last component: what is one directory further down is
// written through the link, outside the destination.
func TestRestoreNotThroughAnUnremovableSymlink(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can remove the symlink")
	}
	repo := repository.TestRepository(t)
	mode := os.FileMode(0o755) | os.ModeDir
	sn, _ := saveSnapshot(t, repo, Snapshot{
		Nodes: map[string]Node{
			"ro": Dir{Mode: mode, Nodes: map[string]Node{
				"dir": Dir{Mode: mode, Nodes: map[string]Node{
					"file": File{Data: "new\n"},
					"sub": Dir{Mode: mode, Nodes: map[string]Node{
						"file": File{Data: "new\n"},
					}},
				}},
			}},
		},
	}, noopGetGenericAttributes)

	base := rtest.TempDir(t)
	dst := filepath.Join(base, "dst")
	outside := filepath.Join(base, "outside")
	rtest.OK(t, os.MkdirAll(filepath.Join(outside, "sub"), 0o755))
	rtest.OK(t, os.WriteFile(filepath.Join(outside, "file"), []byte("outside\n"), 0o644))
	rtest.OK(t, os.WriteFile(filepath.Join(outside, "sub", "file"), []byte("outside\n"), 0o644))
	ro := filepath.Join(dst, "ro")
	rtest.OK(t, os.MkdirAll(ro, 0o755))
	rtest.OK(t, os.Symlink(outside, filepath.Join(ro, "dir")))
	rtest.OK(t, os.Chmod(ro, 0o555))
	t.Cleanup(func() { _ = os.Chmod(ro, 0o755) })

	res := NewRestorer(repo, sn, Options{})
	res.Error = func(location string, err error) error {
		t.Logf("%v: %v", location, err)
		return nil
	}
	_, err := res.RestoreTo(context.TODO(), dst)
	rtest.OK(t, err)

	for _, name := range []string{"file", filepath.Join("sub", "file")} {
		data, err := os.ReadFile(filepath.Join(outside, name))
		rtest.OK(t, err)
		rtest.Assert(t, string(data) == "outside\n",
			"%v, outside the destination, was written through the symlink: %q", name, data)
	}
}
