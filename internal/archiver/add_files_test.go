package archiver

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/restic/restic/internal/checker"
	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/fs"
	"github.com/restic/restic/internal/restic"
	rtest "github.com/restic/restic/internal/test"
)

// addedTestFile writes content to a new file outside the backup, mode 0640,
// modified at mtime, and returns its path.
func addedTestFile(t *testing.T, name, content string, mtime time.Time) string {
	t.Helper()
	p := filepath.Join(rtest.TempDir(t), name)
	rtest.OK(t, os.WriteFile(p, []byte(content), 0o600))
	rtest.OK(t, os.Chmod(p, 0o640))
	rtest.OK(t, os.Chtimes(p, mtime, mtime))
	return p
}

// nodeAt returns the node at p (a slash path from the snapshot's root).
func nodeAt(t *testing.T, repo restic.Repository, sn *data.Snapshot, p string) *data.Node {
	t.Helper()
	id := *sn.Tree
	var node *data.Node
	for _, name := range strings.Split(strings.TrimPrefix(p, "/"), "/") {
		if node != nil {
			if node.Subtree == nil {
				t.Fatalf("%v: %v has no subtree", p, node.Name)
			}
			id = *node.Subtree
		}
		tree, err := data.LoadTree(t.Context(), repo, id)
		rtest.OK(t, err)
		node = nil
		for item := range tree {
			rtest.OK(t, item.Error)
			if item.Node.Name == name {
				node = item.Node
				break
			}
		}
		if node == nil {
			t.Fatalf("%v: no %v in the snapshot", p, name)
		}
	}
	return node
}

func skipOnWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("--add-file is not on Windows")
	}
}

func TestAddFileParse(t *testing.T) {
	good := map[string]AddFile{
		"/.bko-holt/system.json=/run/x": {Path: "/.bko-holt/system.json", File: "/run/x"},
		"/a=b=c":                        {Path: "/a", File: "b=c"},
	}
	for s, want := range good {
		got, err := ParseAddFile(s)
		rtest.OK(t, err)
		rtest.Equals(t, want, got)
		rtest.Equals(t, s, got.String())
	}
	for _, s := range []string{"", "/a", "a=b", "/=b", "/a/=b", "//a=b", "/a//b=c", "/./a=b", "/a/..=b", "/a="} {
		if _, err := ParseAddFile(s); err == nil {
			t.Errorf("%q: no error", s)
		} else if !errors.IsFatal(err) {
			t.Errorf("%q: not fatal: %v", s, err)
		}
	}
}

func TestAddFileSnapshot(t *testing.T) {
	skipOnWindows(t)
	src := TestDir{
		"a": TestFile{Content: "a"},
		"d": TestDir{
			"x": TestFile{Content: "x"},
		},
	}
	mtime := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	sys := addedTestFile(t, "system.json", `{"system":1}`, mtime)
	hdr := addedTestFile(t, "h1.img", "header", mtime.Add(time.Hour))
	newx := addedTestFile(t, "new", "new in d", mtime)

	tempdir, repo := prepareTempdirRepoSrc(t, src)
	defer rtest.Chdir(t, tempdir)()

	arch := New(repo, fs.Track{FS: fs.NewLocal()}, Options{})
	arch.AddFiles = []AddFile{
		{Path: "/.bko-holt/system.json", File: sys},
		{Path: "/.bko-holt/luks-headers/h1.img", File: hdr},
		{Path: "/d/new", File: newx},
	}
	sn, id, summary, err := arch.Snapshot(t.Context(), []string{"."}, SnapshotOptions{Time: time.Now()})
	rtest.OK(t, err)

	TestEnsureSnapshot(t, repo, id, TestDir{
		"a": TestFile{Content: "a"},
		"d": TestDir{
			"x":   TestFile{Content: "x"},
			"new": TestFile{Content: "new in d"},
		},
		".bko-holt": TestDir{
			"system.json": TestFile{Content: `{"system":1}`},
			"luks-headers": TestDir{
				"h1.img": TestFile{Content: "header"},
			},
		},
	})
	checker.TestCheckRepo(t, repo)
	rtest.Equals(t, uint(5), summary.Files.New)

	// FILE's own metadata.
	f := nodeAt(t, repo, sn, "/.bko-holt/system.json")
	rtest.Equals(t, os.FileMode(0o640), f.Mode)
	rtest.Assert(t, f.ModTime.Equal(mtime), "mtime %v, want %v", f.ModTime, mtime)
	rtest.Equals(t, uint32(os.Getuid()), f.UID)
	rtest.Equals(t, uint32(os.Getgid()), f.GID)

	// A made directory: 0700, the first file's owner, its mtime as each
	// time (/.bko-holt/luks-headers/h1.img sorts before system.json).
	for _, p := range []string{"/.bko-holt", "/.bko-holt/luks-headers"} {
		d := nodeAt(t, repo, sn, p)
		rtest.Equals(t, os.ModeDir|0o700, d.Mode)
		want := mtime.Add(time.Hour)
		for _, tm := range []time.Time{d.ModTime, d.AccessTime, d.ChangeTime} {
			rtest.Assert(t, tm.Equal(want), "%v: time %v, want %v", p, tm, want)
		}
		rtest.Equals(t, uint32(os.Getuid()), d.UID)
		rtest.Equals(t, uint32(os.Getgid()), d.GID)
		rtest.Equals(t, f.User, d.User)
		rtest.Equals(t, f.Group, d.Group)
	}
	// A directory the backup has keeps its own.
	fi, err := os.Lstat(filepath.Join(tempdir, "d"))
	rtest.OK(t, err)
	rtest.Equals(t, fi.Mode(), nodeAt(t, repo, sn, "/d").Mode)

	// A second backup with that one as its parent reads the file again,
	// though its size and times are the same.
	rtest.OK(t, os.WriteFile(sys, []byte(`{"system":2}`), 0o640))
	rtest.OK(t, os.Chtimes(sys, mtime, mtime))
	arch2 := New(repo, fs.Track{FS: fs.NewLocal()}, Options{})
	arch2.AddFiles = arch.AddFiles
	arch2.ChangeIgnoreFlags = ChangeIgnoreCtime | ChangeIgnoreInode
	sn2, _, _, err := arch2.Snapshot(t.Context(), []string{"."}, SnapshotOptions{Time: time.Now(), ParentSnapshot: sn})
	rtest.OK(t, err)
	f2 := nodeAt(t, repo, sn2, "/.bko-holt/system.json")
	rtest.Assert(t, f2.Content.String() != f.Content.String(), "the added file was taken from the parent")
}

func TestAddFileTargets(t *testing.T) {
	skipOnWindows(t)
	src := TestDir{
		"sub": TestDir{
			"x": TestFile{Content: "x"},
		},
		"other": TestFile{Content: "o"},
	}
	sys := addedTestFile(t, "system.json", "s", time.Now())

	for _, test := range []struct {
		target, path string
		ok           bool
	}{
		{"sub", "/sub/.bko-holt/system.json", true},
		{"sub", "/.bko-holt/system.json", false},
		{"sub", "/sub", false},
		{"sub", "/subx/f", false},
		{".", "/.bko-holt/system.json", true},
	} {
		t.Run(test.target+test.path, func(t *testing.T) {
			tempdir, repo := prepareTempdirRepoSrc(t, src)
			defer rtest.Chdir(t, tempdir)()
			arch := New(repo, fs.Track{FS: fs.NewLocal()}, Options{})
			// A refusal cancels what is in flight: the tree saver hands
			// its errors to arch.Error, as the backup command's does.
			arch.Error = func(_ string, err error) error { return err }
			arch.AddFiles = []AddFile{{Path: test.path, File: sys}}
			sn, _, _, err := arch.Snapshot(t.Context(), []string{test.target}, SnapshotOptions{Time: time.Now()})
			if !test.ok {
				rtest.Assert(t, err != nil, "no error")
				return
			}
			rtest.OK(t, err)
			rtest.Equals(t, uint64(1), nodeAt(t, repo, sn, test.path).Size)
		})
	}
}

func TestAddFileRefused(t *testing.T) {
	skipOnWindows(t)
	src := TestDir{
		"a": TestFile{Content: "a"},
		"d": TestDir{
			"x": TestFile{Content: "x"},
		},
	}
	sys := addedTestFile(t, "system.json", "s", time.Now())
	link := filepath.Join(filepath.Dir(sys), "link")
	rtest.OK(t, os.Symlink(sys, link))

	for _, test := range []struct {
		name string
		adds []AddFile
		want string
	}{
		{"in the backup", []AddFile{{"/a", sys}}, "is in the backup already"},
		{"a file in a dir", []AddFile{{"/d/x", sys}}, "is in the backup already"},
		{"a dir at PATH", []AddFile{{"/d", sys}}, "is in the backup already"},
		{"a file on the way", []AddFile{{"/a/f", sys}}, "not added"},
		{"twice", []AddFile{{"/n", sys}, {"/n", sys}}, "given twice"},
		{"below another", []AddFile{{"/n", sys}, {"/n/m", sys}}, "given twice, or below"},
		{"a symlink", []AddFile{{"/n", link}}, "isn't a regular file"},
		{"a directory", []AddFile{{"/n", filepath.Dir(sys)}}, "isn't a regular file"},
		{"missing", []AddFile{{"/n", sys + ".none"}}, "can't read"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tempdir, repo := prepareTempdirRepoSrc(t, src)
			defer rtest.Chdir(t, tempdir)()
			arch := New(repo, fs.Track{FS: fs.NewLocal()}, Options{})
			arch.Error = func(_ string, err error) error { return err }
			arch.AddFiles = test.adds
			_, _, _, err := arch.Snapshot(t.Context(), []string{"."}, SnapshotOptions{Time: time.Now()})
			rtest.Assert(t, err != nil, "no error")
			rtest.Assert(t, strings.Contains(err.Error(), test.want), "error %q, want %q", err, test.want)
		})
	}
}

func TestAddFileExcluded(t *testing.T) {
	skipOnWindows(t)
	src := TestDir{
		".bko-holt": TestDir{
			"system.json": TestFile{Content: "an older backup's"},
			"stray":       TestFile{Content: "left out too"},
		},
		"a": TestFile{Content: "a"},
	}
	sys := addedTestFile(t, "system.json", "ours", time.Now())
	tempdir, repo := prepareTempdirRepoSrc(t, src)
	defer rtest.Chdir(t, tempdir)()

	arch := New(repo, fs.Track{FS: fs.NewLocal()}, Options{})
	arch.SelectByName = func(item string) bool {
		return filepath.Base(item) != ".bko-holt"
	}
	arch.AddFiles = []AddFile{{"/.bko-holt/system.json", sys}}
	_, id, _, err := arch.Snapshot(t.Context(), []string{"."}, SnapshotOptions{Time: time.Now()})
	rtest.OK(t, err)
	TestEnsureSnapshot(t, repo, id, TestDir{
		".bko-holt": TestDir{
			"system.json": TestFile{Content: "ours"},
		},
		"a": TestFile{Content: "a"},
	})
}

// addedFaultFS is the local file system, but FILE, the one --add-file adds,
// fails as told: each read once it is open (failRead), or each open after
// the first (vanish: removed between the checks and the save).
type addedFaultFS struct {
	fs.FS
	file string
	// byBase: file is a base name, not the path.
	byBase   bool
	failRead bool
	vanish   bool
	opens    int
}

type failingReadFile struct{ fs.File }

func (f failingReadFile) Read([]byte) (int, error) {
	return 0, errors.New("input/output error (a bad sector)")
}

func (fsys *addedFaultFS) OpenFile(name string, flag int, metadataOnly bool) (fs.File, error) {
	if name != fsys.file && !(fsys.byBase && filepath.Base(name) == fsys.file) {
		return fsys.FS.OpenFile(name, flag, metadataOnly)
	}
	fsys.opens++
	if fsys.vanish && fsys.opens > 1 {
		return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrNotExist}
	}
	f, err := fsys.FS.OpenFile(name, flag, metadataOnly)
	if err != nil || !fsys.failRead {
		return f, err
	}
	return failingReadFile{f}, nil
}

// An added FILE that can't be read while it is saved fails the backup, no
// snapshot saved, though the backup command's error handler only warns
// about a file of the backup's own and goes on.
func TestAddFileReadErrorFails(t *testing.T) {
	skipOnWindows(t)
	src := TestDir{
		"a": TestFile{Content: "a"},
	}
	sys := addedTestFile(t, "system.json", "s", time.Now())

	for _, test := range []struct {
		name     string
		failRead bool
		vanish   bool
	}{
		{"a read error", true, false},
		{"gone before the save", false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			tempdir, repo := prepareTempdirRepoSrc(t, src)
			defer rtest.Chdir(t, tempdir)()
			fsys := &addedFaultFS{FS: fs.NewLocal(), file: sys, failRead: test.failRead, vanish: test.vanish}
			arch := New(repo, fs.Track{FS: fsys}, Options{})
			var warned []string
			arch.Error = func(item string, err error) error {
				warned = append(warned, item)
				return nil
			}
			arch.AddFiles = []AddFile{{"/.bko-holt/system.json", sys}}
			sn, _, _, err := arch.Snapshot(t.Context(), []string{"."}, SnapshotOptions{Time: time.Now()})
			rtest.Assert(t, err != nil, "no error, snapshot %v", sn)
			rtest.Assert(t, errors.IsFatal(err), "not fatal: %v", err)
			rtest.Assert(t, strings.Contains(err.Error(), "--add-file: can't read "+sys), "error %q", err)
			rtest.Assert(t, !strings.Contains(err.Error(), "context canceled"), "error %q", err)
			for _, w := range warned {
				rtest.Assert(t, w != sys, "only warned about %v", w)
			}
		})
	}

	// A file of the backup's own that can't be read is still only warned
	// about.
	tempdir, repo := prepareTempdirRepoSrc(t, src)
	defer rtest.Chdir(t, tempdir)()
	fsys := &addedFaultFS{FS: fs.NewLocal(), file: "a", byBase: true, failRead: true}
	arch := New(repo, fs.Track{FS: fsys}, Options{})
	var warned []string
	arch.Error = func(item string, err error) error {
		warned = append(warned, item)
		return nil
	}
	arch.AddFiles = []AddFile{{"/.bko-holt/system.json", sys}}
	sn, _, _, err := arch.Snapshot(t.Context(), []string{"."}, SnapshotOptions{Time: time.Now()})
	rtest.OK(t, err)
	rtest.Assert(t, len(warned) == 1 && filepath.Base(warned[0]) == "a", "warned about %v", warned)
	rtest.Equals(t, uint64(1), nodeAt(t, repo, sn, "/.bko-holt/system.json").Size)
}

// The first FILE below a made directory is the first by PATH's parts, as
// rustic-bko has it: /x/a/g before /x/a-b/f.
func TestAddFileMadeDirOrder(t *testing.T) {
	skipOnWindows(t)
	src := TestDir{"a": TestFile{Content: "a"}}
	mtime := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	f := addedTestFile(t, "f", "f", mtime)
	g := addedTestFile(t, "g", "g", mtime.Add(time.Hour))
	tempdir, repo := prepareTempdirRepoSrc(t, src)
	defer rtest.Chdir(t, tempdir)()
	arch := New(repo, fs.Track{FS: fs.NewLocal()}, Options{})
	arch.AddFiles = []AddFile{{"/x/a-b/f", f}, {"/x/a/g", g}}
	sn, _, _, err := arch.Snapshot(t.Context(), []string{"."}, SnapshotOptions{Time: time.Now()})
	rtest.OK(t, err)
	d := nodeAt(t, repo, sn, "/x")
	rtest.Assert(t, d.ModTime.Equal(mtime.Add(time.Hour)), "/x's mtime %v, want g's", d.ModTime)
	rtest.Assert(t, addPathLess("/x/a/g", "/x/a-b/f"), "order")
	rtest.Assert(t, !addPathLess("/x/a-b/f", "/x/a/g"), "order")
	rtest.Assert(t, addPathLess("/a", "/a.b") && addPathLess("/a/x", "/a.b"), "order")
}
