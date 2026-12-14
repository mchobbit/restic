//go:build !windows

package restorer

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/restic/restic/internal/archiver"
	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/fs"
	"github.com/restic/restic/internal/repository"
	"github.com/restic/restic/internal/restic"
	rtest "github.com/restic/restic/internal/test"
	"golang.org/x/sys/unix"
)

// exactBackup backs up the directory src with real access times, and
// returns the snapshot of src (its tree, and its node for the target).
func exactBackup(t *testing.T, repo restic.Repository, src string) (*data.Snapshot, *data.Node) {
	t.Helper()
	local := fs.NewLocal()
	arch := archiver.New(repo, local, archiver.Options{})
	arch.WithAtime = true
	sn, _, _, err := arch.Snapshot(context.Background(), []string{src}, archiver.SnapshotOptions{Time: time.Now()})
	rtest.OK(t, err)
	tree, node, err := data.FindTreeDirectoryNode(context.Background(), repo, sn.Tree, src)
	rtest.OK(t, err)
	sn.Tree = tree
	return sn, node
}

// inodes lists every entry at or below dir with its inode and change time.
// It lists directories through fs.Local, as the restorer does, which leaves
// their atimes alone (O_NOATIME): a plain listing would move them.
func inodes(t *testing.T, dir string) []string {
	t.Helper()
	var list []string
	var walk func(path string)
	walk = func(path string) {
		fi, err := os.Lstat(path)
		rtest.OK(t, err)
		ext := fs.ExtendedStat(fi)
		list = append(list, fmt.Sprintf("%v %d %v", path, ext.Inode, ext.ChangeTime.UnixNano()))
		if !fi.IsDir() {
			return
		}
		names, err := fs.Readdirnames(fs.NewLocal(), path, fs.O_NOFOLLOW)
		rtest.OK(t, err)
		for _, name := range names {
			walk(filepath.Join(path, name))
		}
	}
	walk(dir)
	sort.Strings(list)
	return list
}

// readsKeepAtimes tells whether reading a file and listing a directory in
// dir, as the restorer does (fs.SetNoatime, fs.Readdirnames), leave their
// atimes alone: a mount with noatime, or Linux's O_NOATIME.  On the BSDs,
// which have no O_NOATIME, a mount with atimes (UFS, NetBSD's FFS as
// installed) moves them, and --exact sets them back, which moves the
// change times too.
func readsKeepAtimes(t *testing.T, dir string) bool {
	t.Helper()
	probe := filepath.Join(dir, ".atime-probe")
	rtest.OK(t, os.Mkdir(probe, 0o755))
	defer func() { _ = os.RemoveAll(probe) }()
	file := filepath.Join(probe, "f")
	rtest.OK(t, os.WriteFile(file, []byte("probe"), 0o644))
	old := time.Date(2001, 9, 9, 1, 46, 40, 0, time.UTC)
	for _, p := range []string{file, probe} {
		rtest.OK(t, os.Chtimes(p, old, old.Add(time.Hour)))
	}
	// to the end: FreeBSD's UFS moves the atime of a read that reaches it,
	// and not always of one that doesn't
	f, err := fs.OpenFile(file, fs.O_RDONLY|fs.O_NOFOLLOW, 0)
	rtest.OK(t, err)
	fs.SetNoatime(f)
	_, err = io.ReadAll(f)
	rtest.OK(t, err)
	rtest.OK(t, f.Close())
	_, err = fs.Readdirnames(fs.NewLocal(), probe, fs.O_NOFOLLOW)
	rtest.OK(t, err)
	for _, p := range []string{file, probe} {
		fi, err := os.Lstat(p)
		rtest.OK(t, err)
		if !fs.ExtendedStat(fi).AccessTime.Equal(old) {
			return false
		}
	}
	return true
}

// withoutChangeTimes is a list of inodes' without their change times.
func withoutChangeTimes(list []string) []string {
	out := make([]string, len(list))
	for i, line := range list {
		out[i] = line[:strings.LastIndexByte(line, ' ')]
	}
	return out
}

// An --exact restore over a tree that already matches changes nothing: no
// entry's inode or change time moves, the target's either, nor a hard-linked
// file's, whose names are the snapshot's.  On a mount where reading a file
// or listing a directory moves its atime (readsKeepAtimes) only the inodes
// stay: the restore's own reads move the atimes, which it sets back.  (Not
// with symlinks on a mount with atimes either: reading one moves its atime;
// TestRestoreExactSymlinks.)
func TestRestoreExactOverAMatchingTree(t *testing.T) {
	tmp := rtest.TempDir(t)
	src := filepath.Join(tmp, "src")
	rtest.OK(t, os.MkdirAll(filepath.Join(src, "etc", "empty"), 0o755))
	rtest.OK(t, os.WriteFile(filepath.Join(src, "etc", "cfg"), []byte("cfg"), 0o600))
	rtest.OK(t, os.Link(filepath.Join(src, "etc", "cfg"), filepath.Join(src, "etc", "cfg-link")))
	rtest.OK(t, os.WriteFile(filepath.Join(src, "big"), make([]byte, 3<<20), 0o644))
	rtest.OK(t, unix.Mkfifo(filepath.Join(src, "fifo"), 0o640))
	old := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	for _, p := range []string{"etc/cfg", "big", "etc/empty", "etc", "."} {
		rtest.OK(t, os.Chtimes(filepath.Join(src, p), old.Add(-time.Hour), old))
	}
	repo := repository.TestRepository(t)
	sn, node := exactBackup(t, repo, src)

	dst := filepath.Join(tmp, "dst")
	keepAtimes := readsKeepAtimes(t, tmp)
	for i := 0; i < 2; i++ {
		res := NewRestorer(repo, sn, Options{Exact: true})
		res.TargetNode = node
		before := inodes(t, tmp)
		ctx, cancel := context.WithCancel(context.Background())
		_, err := res.RestoreTo(ctx, dst)
		cancel()
		rtest.OK(t, err)
		if i == 1 {
			after := inodes(t, tmp)
			if !keepAtimes {
				t.Log("reads move atimes here: comparing inodes alone")
				before, after = withoutChangeTimes(before), withoutChangeTimes(after)
			}
			rtest.Equals(t, strings.Join(before, "\n"), strings.Join(after, "\n"), "an exact restore again")
		}
	}
	fi, err := os.Lstat(dst)
	rtest.OK(t, err)
	rtest.Assert(t, fi.ModTime().Equal(old), "the target's mtime %v", fi.ModTime())
}

// Under --exact a file with other names gets one of its own before it is
// written or given metadata: the other names keep their contents and
// metadata.  The snapshot's hard links are made.
func TestRestoreExactHardLinks(t *testing.T) {
	repo := repository.TestRepository(t)
	for _, test := range []struct {
		name string
		file File
	}{
		{"other contents", File{Data: "new", Mode: 0o644}},
		{"other mode", File{Data: "old", Mode: 0o600}},
	} {
		sn, _ := saveSnapshot(t, repo, Snapshot{Nodes: map[string]Node{"a": test.file}}, noopGetGenericAttributes)
		tmp := rtest.TempDir(t)
		dst, outside := filepath.Join(tmp, "dst"), filepath.Join(tmp, "outside")
		rtest.OK(t, os.Mkdir(dst, 0o755))
		rtest.OK(t, os.WriteFile(outside, []byte("old"), 0o644))
		rtest.OK(t, os.Link(outside, filepath.Join(dst, "a")))

		exactRestore(t, repo, sn, dst)
		got, err := os.ReadFile(filepath.Join(dst, "a"))
		rtest.OK(t, err)
		rtest.Equals(t, test.file.Data, string(got), test.name)
		got, err = os.ReadFile(outside)
		rtest.OK(t, err)
		rtest.Equals(t, "old", string(got), test.name+": the other name's contents")
		fi, err := os.Lstat(outside)
		rtest.OK(t, err)
		rtest.Equals(t, os.FileMode(0o644), fi.Mode().Perm(), test.name+": the other name's mode")
		ai, err := os.Lstat(filepath.Join(dst, "a"))
		rtest.OK(t, err)
		rtest.Equals(t, test.file.Mode, ai.Mode().Perm(), test.name+": the mode")
	}
}

// linkedNames returns the inode and change time of each of names in dir,
// and checks that they are one file.
func linkedNames(t *testing.T, dir string, names ...string) (uint64, int64) {
	t.Helper()
	first, err := os.Lstat(filepath.Join(dir, names[0]))
	rtest.OK(t, err)
	for _, name := range names[1:] {
		fi, err := os.Lstat(filepath.Join(dir, name))
		rtest.OK(t, err)
		rtest.Assert(t, os.SameFile(first, fi), "%v isn't %v", name, names[0])
	}
	ext := fs.ExtendedStat(first)
	return ext.Inode, ext.ChangeTime.UnixNano()
}

// Under --exact a hard-linked file whose names in the target are already
// exactly the snapshot's, with its contents, is left alone: it keeps its
// inode, and its change time.  One that shares its file with a name outside
// the target gets a file of its own, which the outside name never sees,
// and so does one whose contents need writing.
func TestRestoreExactHardLinksKept(t *testing.T) {
	repo := repository.TestRepository(t)
	sn, _ := saveSnapshot(t, repo, Snapshot{Nodes: map[string]Node{
		"a": File{Data: "x", Links: 2, Inode: 7, Mode: 0o640},
		"b": File{Data: "x", Links: 2, Inode: 7, Mode: 0o640},
	}}, noopGetGenericAttributes)
	restore := func(dst string) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_, err := NewRestorer(repo, sn, Options{Exact: true}).RestoreTo(ctx, dst)
		rtest.OK(t, err)
	}
	check := func(dst string) {
		t.Helper()
		for _, name := range []string{"a", "b"} {
			data, err := os.ReadFile(filepath.Join(dst, name))
			rtest.OK(t, err)
			rtest.Equals(t, "x", string(data), name)
		}
	}

	// two names that aren't linked are linked, and stay so
	dst := rtest.TempDir(t)
	rtest.OK(t, os.WriteFile(filepath.Join(dst, "a"), []byte("x"), 0o644))
	rtest.OK(t, os.WriteFile(filepath.Join(dst, "b"), []byte("x"), 0o644))
	restore(dst)
	inode, ctime := linkedNames(t, dst, "a", "b")
	restore(dst)
	inode2, ctime2 := linkedNames(t, dst, "a", "b")
	rtest.Equals(t, inode, inode2, "the inode of a kept group")
	rtest.Equals(t, ctime, ctime2, "the change time of a kept group")
	check(dst)

	for _, test := range []struct {
		name, data string
	}{
		{"a name outside the target", "x"},
		{"other contents", "y"},
	} {
		tmp := rtest.TempDir(t)
		dst, outside := filepath.Join(tmp, "dst"), filepath.Join(tmp, "outside")
		rtest.OK(t, os.Mkdir(dst, 0o755))
		rtest.OK(t, os.WriteFile(outside, []byte(test.data), 0o644))
		rtest.OK(t, os.Link(outside, filepath.Join(dst, "a")))
		rtest.OK(t, os.Link(outside, filepath.Join(dst, "b")))
		restore(dst)
		linkedNames(t, dst, "a", "b")
		check(dst)
		fi, err := os.Lstat(outside)
		rtest.OK(t, err)
		rtest.Equals(t, uint64(1), fs.ExtendedStat(fi).Links, test.name+": the outside name's links")
		rtest.Equals(t, os.FileMode(0o644), fi.Mode().Perm(), test.name+": the outside name's mode")
		data, err := os.ReadFile(outside)
		rtest.OK(t, err)
		rtest.Equals(t, test.data, string(data), test.name+": the outside name's contents")
	}

	// the names linked, but with other contents: written, and linked
	dst = rtest.TempDir(t)
	rtest.OK(t, os.WriteFile(filepath.Join(dst, "a"), []byte("y"), 0o640))
	rtest.OK(t, os.Link(filepath.Join(dst, "a"), filepath.Join(dst, "b")))
	restore(dst)
	linkedNames(t, dst, "a", "b")
	check(dst)
}

// Under --exact a file whose hard link can't be broken is left as it is,
// with an error (the restore exits 1): no contents, no metadata, and none
// of the snapshot's other names for it linked to it, so that nothing
// reaches the name outside the target.
func TestRestoreExactUnbrokenLink(t *testing.T) {
	defer func(orig func(string) (bool, error)) { breakHardLink = orig }(breakHardLink)
	breakHardLink = func(path string) (bool, error) {
		return false, &os.PathError{Op: "unlink", Path: path, Err: os.ErrPermission}
	}
	repo := repository.TestRepository(t)
	for _, test := range []struct {
		name   string
		nodes  map[string]Node
		errors []string
	}{
		{"other contents", map[string]Node{"a": File{Data: "new", Mode: 0o600}}, []string{"/a"}},
		{"other mode", map[string]Node{"a": File{Data: "old", Mode: 0o600}}, []string{"/a"}},
		{"a hard-linked file", map[string]Node{
			"a": File{Data: "old", Mode: 0o600, Links: 2, Inode: 7},
			"b": File{Data: "old", Mode: 0o600, Links: 2, Inode: 7},
		}, []string{"/a", "/b"}},
	} {
		sn, _ := saveSnapshot(t, repo, Snapshot{Nodes: test.nodes}, noopGetGenericAttributes)
		tmp := rtest.TempDir(t)
		dst, outside := filepath.Join(tmp, "dst"), filepath.Join(tmp, "outside")
		rtest.OK(t, os.Mkdir(dst, 0o755))
		rtest.OK(t, os.WriteFile(outside, []byte("old"), 0o644))
		rtest.OK(t, os.Link(outside, filepath.Join(dst, "a")))

		res := NewRestorer(repo, sn, Options{Exact: true})
		var errs []string
		res.Error = func(location string, err error) error {
			errs = append(errs, location)
			return nil
		}
		ctx, cancel := context.WithCancel(context.Background())
		_, err := res.RestoreTo(ctx, dst)
		cancel()
		rtest.OK(t, err)
		rtest.Equals(t, test.errors, errs, test.name)

		linkedNames(t, tmp, "outside", "dst/a")
		fi, err := os.Lstat(outside)
		rtest.OK(t, err)
		rtest.Equals(t, os.FileMode(0o644), fi.Mode().Perm(), test.name+": the outside name's mode")
		rtest.Equals(t, uint64(2), fs.ExtendedStat(fi).Links, test.name+": the outside name's links")
		data, err := os.ReadFile(outside)
		rtest.OK(t, err)
		rtest.Equals(t, "old", string(data), test.name+": the outside name's contents")
		_, err = os.Lstat(filepath.Join(dst, "b"))
		rtest.Assert(t, errors.Is(err, os.ErrNotExist), "%v: b made: %v", test.name, err)
	}
}

// Under --exact an entry of the snapshot named as the temporary file a
// broken hard link was cloned into in 0.19.1+backotter.7 (.bko-exact-NAME)
// is no such file: it is restored, contents and all.
func TestRestoreExactTempNameCollision(t *testing.T) {
	tmp := rtest.TempDir(t)
	src := filepath.Join(tmp, "src")
	rtest.OK(t, os.MkdirAll(src, 0o755))
	big := make([]byte, 4<<20)
	_, err := rand.Read(big)
	rtest.OK(t, err)
	rtest.OK(t, os.WriteFile(filepath.Join(src, ".bko-exact-foo"), big, 0o644))
	rtest.OK(t, os.WriteFile(filepath.Join(src, "foo"), []byte("foo"), 0o644))
	repo := repository.TestRepository(t)
	sn, node := exactBackup(t, repo, src)

	dst := filepath.Join(tmp, "dst")
	res := NewRestorer(repo, sn, Options{})
	res.TargetNode = node
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err = res.RestoreTo(ctx, dst)
	rtest.OK(t, err)
	// since then, its last byte changed, and foo is linked to a file
	// outside the target
	f, err := os.OpenFile(filepath.Join(dst, ".bko-exact-foo"), os.O_WRONLY, 0)
	rtest.OK(t, err)
	_, err = f.WriteAt([]byte{^big[len(big)-1]}, int64(len(big)-1))
	rtest.OK(t, err)
	rtest.OK(t, f.Close())
	outside := filepath.Join(tmp, "outside")
	rtest.OK(t, os.Remove(filepath.Join(dst, "foo")))
	rtest.OK(t, os.WriteFile(outside, []byte("foo"), 0o644))
	rtest.OK(t, os.Link(outside, filepath.Join(dst, "foo")))

	res = NewRestorer(repo, sn, Options{Exact: true})
	res.TargetNode = node
	exactRestoreWith(t, res, dst)
	got, err := os.ReadFile(filepath.Join(dst, ".bko-exact-foo"))
	rtest.OK(t, err)
	rtest.Assert(t, bytes.Equal(big, got), ".bko-exact-foo restored wrong")
	fi, err := os.Lstat(outside)
	rtest.OK(t, err)
	rtest.Equals(t, uint64(1), fs.ExtendedStat(fi).Links, "the outside name's links")
	entries, err := os.ReadDir(dst)
	rtest.OK(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	rtest.Equals(t, []string{".bko-exact-foo", "foo"}, names, "a temporary file left")
}

// A file --clone-from can't clone (no reflinks, or none on this system) is
// written sparse when it is new: the clone that failed made nothing first.
func TestRestoreExactCloneFailsSparse(t *testing.T) {
	parts := []string{"start", string(make([]byte, 4<<20)), "end"}
	size := int64(len(strings.Join(parts, "")))
	repo := repository.TestRepository(t)
	sn, _ := saveSnapshot(t, repo, Snapshot{Nodes: map[string]Node{
		"live": Dir{Nodes: map[string]Node{"f": File{DataParts: parts}}},
		"snap": Dir{Nodes: map[string]Node{"f": File{DataParts: parts}}},
	}}, noopGetGenericAttributes)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	top := rtest.TempDir(t)
	_, err := NewRestorer(repo, sn, Options{Sparse: true}).RestoreTo(ctx, top)
	rtest.OK(t, err)
	live := filepath.Join(top, "live")
	probe := filepath.Join(top, "probe")
	reflinks := fs.CloneFile(filepath.Join(live, "f"), probe, size) == nil
	_ = os.Remove(probe)

	liveTree, err := data.FindTreeDirectory(ctx, repo, sn.Tree, "/live")
	rtest.OK(t, err)
	snapTree, err := data.FindTreeDirectory(ctx, repo, sn.Tree, "/snap")
	rtest.OK(t, err)
	dst := filepath.Join(rtest.TempDir(t), "snap")
	sources, err := NewCloneSources(ctx, repo, *liveTree, live, dst)
	rtest.OK(t, err)
	snapSn := *sn
	snapSn.Tree = snapTree
	res := NewRestorer(repo, &snapSn, Options{Exact: true, Sparse: true})
	res.CloneSources = sources
	exactRestoreWith(t, res, dst)
	files, _ := res.Cloned()
	if reflinks {
		rtest.Equals(t, uint64(1), files, "files cloned")
		return
	}
	rtest.Equals(t, uint64(0), files, "files cloned without reflinks")
	got := getBlockCount(t, filepath.Join(dst, "f")) * 512
	rtest.Assert(t, got < size/2, "not written sparse: %d bytes of blocks for %d", got, size)
}

// Under --exact a symlink to the same target stays; one to another is
// replaced.
func TestRestoreExactSymlinks(t *testing.T) {
	repo := repository.TestRepository(t)
	sn, _ := saveSnapshot(t, repo, Snapshot{Nodes: map[string]Node{
		"same":  Symlink{Target: "t"},
		"other": Symlink{Target: "u"},
	}}, noopGetGenericAttributes)
	dst := rtest.TempDir(t)
	rtest.OK(t, os.Symlink("t", filepath.Join(dst, "same")))
	rtest.OK(t, os.Symlink("v", filepath.Join(dst, "other")))
	before, err := os.Lstat(filepath.Join(dst, "same"))
	rtest.OK(t, err)

	exactRestore(t, repo, sn, dst)
	after, err := os.Lstat(filepath.Join(dst, "same"))
	rtest.OK(t, err)
	rtest.Assert(t, os.SameFile(before, after), "the same symlink replaced")
	link, err := os.Readlink(filepath.Join(dst, "other"))
	rtest.OK(t, err)
	rtest.Equals(t, "u", link)
}

// --delete holds open one name at a time of the files the restore replaced
// another name of (removeUnexpected): each is removed before the next is
// held, so that a directory of many takes no more descriptors.
func TestRestoreDeleteHoldsOneReplacedName(t *testing.T) {
	defer func(orig func(string) func() error) { clearFlagsHeld = orig }(clearFlagsHeld)
	var holds, held, most int
	clearFlagsHeld = func(path string) func() error {
		holds++
		held++
		most = max(most, held)
		return func() error {
			held--
			return nil
		}
	}
	repo := repository.TestRepository(t)
	sn, _ := saveSnapshot(t, repo, Snapshot{Nodes: map[string]Node{"f": File{Data: "snapshot"}}}, noopGetGenericAttributes)
	sn.ProgramVersion = "restic 0.19.1" + data.BackOtterBuild + ".10"
	tmp := rtest.TempDir(t)
	dst, outside := filepath.Join(tmp, "dst"), filepath.Join(tmp, "outside")
	rtest.OK(t, os.MkdirAll(filepath.Join(dst, "d"), 0o755))
	rtest.OK(t, os.WriteFile(outside, []byte("outside"), 0o644))
	names := []string{"f", "d/x1", "d/x2", "d/x3"}
	for _, name := range names {
		rtest.OK(t, os.Link(outside, filepath.Join(dst, name)))
	}

	exactRestoreWith(t, NewRestorer(repo, sn, Options{Delete: true}), dst)
	rtest.Equals(t, len(names), holds, "names held")
	rtest.Equals(t, 1, most, "names held at once")
	_, err := os.Lstat(filepath.Join(dst, "d"))
	rtest.Assert(t, errors.Is(err, os.ErrNotExist), "d not removed: %v", err)
	got, err := os.ReadFile(outside)
	rtest.OK(t, err)
	rtest.Equals(t, "outside", string(got))
}

// --exact replaces a directory in the way of a symbolic link, a FIFO or a
// later name of a hard-linked file, with what is in it (a usr-merged lib64
// over a base that has the directory).
func TestRestoreExactDirectoryInTheWay(t *testing.T) {
	tmp := rtest.TempDir(t)
	src := filepath.Join(tmp, "src")
	rtest.OK(t, os.Mkdir(src, 0o755))
	rtest.OK(t, os.Symlink("usr/lib64", filepath.Join(src, "lib64")))
	rtest.OK(t, unix.Mkfifo(filepath.Join(src, "pipe"), 0o600))
	rtest.OK(t, os.WriteFile(filepath.Join(src, "h1"), []byte("linked"), 0o644))
	rtest.OK(t, os.Link(filepath.Join(src, "h1"), filepath.Join(src, "h2")))
	repo := repository.TestRepository(t)
	sn, node := exactBackup(t, repo, src)

	dst := filepath.Join(tmp, "dst")
	for _, name := range []string{"lib64", "pipe", "h2"} {
		rtest.OK(t, os.MkdirAll(filepath.Join(dst, name), 0o755))
		rtest.OK(t, os.WriteFile(filepath.Join(dst, name, "stale"), []byte("stale"), 0o644))
	}

	res := NewRestorer(repo, sn, Options{Exact: true})
	res.TargetNode = node
	var errs []string
	res.Error = func(location string, err error) error {
		errs = append(errs, location+": "+err.Error())
		return nil
	}
	_, err := res.RestoreTo(context.TODO(), dst)
	rtest.OK(t, err)
	if len(errs) != 0 {
		t.Errorf("restore errors: %q", errs)
	}

	if link, err := os.Readlink(filepath.Join(dst, "lib64")); err != nil || link != "usr/lib64" {
		t.Errorf("lib64 is not the symbolic link: %q, %v", link, err)
	}
	if fi, err := os.Lstat(filepath.Join(dst, "pipe")); err != nil || fi.Mode()&os.ModeNamedPipe == 0 {
		t.Errorf("pipe is not a FIFO: %v", err)
	}
	if !sameFile(filepath.Join(dst, "h1"), filepath.Join(dst, "h2")) {
		t.Errorf("h2 is not a link of h1")
	}
}
