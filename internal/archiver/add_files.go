package archiver

// BackOtter: backup --add-file PATH=FILE puts the regular file FILE, read
// from outside the backed-up paths, at PATH in the snapshot, with FILE's own
// metadata.  rustic-bko has the same option, with the same rules.

import (
	"context"
	"os"
	"path"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/fs"
)

// AddFile is one --add-file PATH=FILE: the regular file File (a symbolic
// link isn't followed), put at Path in the snapshot.  Path is absolute,
// slash-separated, below one of the backup's targets, with no empty, "." or
// ".." part and no "/" at its end; it can't hold "=" (the first one ends
// it).
type AddFile struct {
	Path string
	File string
}

// String gives the option's value, PATH=FILE.
func (a AddFile) String() string {
	return a.Path + "=" + a.File
}

// ParseAddFile parses --add-file's PATH=FILE.
func ParseAddFile(s string) (AddFile, error) {
	p, file, ok := strings.Cut(s, "=")
	if !ok {
		return AddFile{}, errors.Fatalf("--add-file %v: not PATH=FILE", s)
	}
	if err := checkAddPath(p); err != nil {
		return AddFile{}, err
	}
	if file == "" {
		return AddFile{}, errors.Fatalf("--add-file %v=: no FILE", p)
	}
	return AddFile{Path: p, File: file}, nil
}

func checkAddPath(p string) error {
	rest, ok := strings.CutPrefix(p, "/")
	bad := !ok || rest == "" || strings.ContainsRune(p, 0)
	if !bad {
		for _, c := range strings.Split(rest, "/") {
			if c == "" || c == "." || c == ".." {
				bad = true
				break
			}
		}
	}
	if bad {
		return errors.Fatalf("--add-file %v=...: PATH must be absolute, below the snapshot's root, with no empty, . or .. part and no / at its end", p)
	}
	return nil
}

// addedDirMode is the mode of a directory --add-file makes.
const addedDirMode = os.ModeDir | 0o700

// addedEntry is what --add-file puts in a directory: a file it adds (file
// is FILE), or a directory it makes on the way to one (file is "").
type addedEntry struct {
	file string
	// owner gives a made directory's owner and times: the node of the
	// first FILE below it, by PATH.
	owner *data.Node
}

// addPathLess orders --add-file PATHs by their parts, as rustic-bko orders
// them (Rust's Path::cmp): "/x/a/g" before "/x/a-b/f", though "-" sorts
// before "/" as a string.  The first FILE below a made directory, which
// gives it its owner and times, is the same in both.
func addPathLess(a, b string) bool {
	return slices.Compare(strings.Split(a, "/"), strings.Split(b, "/")) < 0
}

// under reports whether p is below root, both slash-separated tree paths.
func under(p, root string) bool {
	if root == "/" {
		return p != "/"
	}
	return strings.HasPrefix(p, root+"/")
}

// prepareAdded checks arch.AddFiles against the targets the backup was given
// (each PATH below one of them, none given twice or below another, each
// FILE a regular file) and sets arch.added: by directory, by name, what
// goes in it.  Paths are tree paths: a target's is its path components
// under "/" (".", "/" and ".." are the tree's root).
func (arch *Archiver) prepareAdded(targets []string) error {
	arch.added = nil
	arch.addedPlaced = nil
	arch.addedFiles = nil
	arch.addedMu.Lock()
	arch.addedErr = nil
	arch.addedMu.Unlock()
	if len(arch.AddFiles) == 0 {
		return nil
	}
	if runtime.GOOS == "windows" {
		return errors.Fatal("--add-file: not on Windows")
	}
	adds := append([]AddFile(nil), arch.AddFiles...)
	sort.Slice(adds, func(i, j int) bool { return addPathLess(adds[i].Path, adds[j].Path) })
	for i, a := range adds {
		if err := checkAddPath(a.Path); err != nil {
			return err
		}
		for _, b := range adds[:i] {
			if a.Path == b.Path || under(a.Path, b.Path) {
				return errors.Fatalf("--add-file %v: given twice, or below another --add-file's PATH", a.Path)
			}
		}
	}

	roots := make([]string, 0, len(targets))
	for _, t := range targets {
		pc, _ := pathComponents(arch.FS, t, false)
		roots = append(roots, "/"+strings.Join(pc, "/"))
	}

	arch.added = make(map[string]map[string]*addedEntry)
	arch.addedPlaced = make(map[string]bool)
	arch.addedFiles = make(map[string]bool)
	put := func(p string, e *addedEntry) {
		dir, name := path.Dir(p), path.Base(p)
		if arch.added[dir] == nil {
			arch.added[dir] = make(map[string]*addedEntry)
		}
		if _, ok := arch.added[dir][name]; !ok {
			arch.added[dir][name] = e
		}
	}
	for _, a := range adds {
		root := ""
		for _, r := range roots {
			if under(a.Path, r) && len(r) > len(root) {
				root = r
			}
		}
		if root == "" {
			return errors.Fatalf("--add-file %v: not below the backup's targets (%v)", a.Path, strings.Join(roots, ", "))
		}
		owner, err := arch.addedFileNode(a.File)
		if err != nil {
			return err
		}
		put(a.Path, &addedEntry{file: a.File})
		for d := path.Dir(a.Path); d != root && under(d, root); d = path.Dir(d) {
			put(d, &addedEntry{owner: owner})
		}
		arch.addedPlaced[a.Path] = false
		arch.addedFiles[a.File] = true
	}
	return nil
}

// addedFileNode checks that file, an --add-file FILE, is a regular file, and
// returns its node (for its owner and times).
func (arch *Archiver) addedFileNode(file string) (*data.Node, error) {
	meta, err := arch.FS.OpenFile(file, fs.O_NOFOLLOW, true)
	if err != nil {
		return nil, errors.Fatalf("--add-file: can't read %v: %v", file, err)
	}
	defer func() { _ = meta.Close() }()
	fi, err := meta.Stat()
	if err != nil {
		return nil, errors.Fatalf("--add-file: can't read %v: %v", file, err)
	}
	if !fi.Mode.IsRegular() {
		return nil, errors.Fatalf("--add-file: %v isn't a regular file (a symbolic link isn't followed)", file)
	}
	node, err := meta.ToNode(true, func(string, ...any) {})
	if node == nil {
		return nil, errors.Fatalf("--add-file: can't read the metadata of %v: %v", file, err)
	}
	return node, nil
}

// addedNames returns the names of what --add-file puts in the directory at
// snPath, sorted.
func (arch *Archiver) addedNames(snPath string) []string {
	m := arch.added[snPath]
	if len(m) == 0 {
		return nil
	}
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// addedIsFile reports whether --add-file puts a file (not a directory it
// makes) at name in the directory snPath.
func (arch *Archiver) addedIsFile(snPath, name string) bool {
	e := arch.added[snPath][name]
	return e != nil && e.file != ""
}

// addedConflict is the error for an --add-file PATH the backup has.
func (arch *Archiver) addedConflict(p string) error {
	return arch.addedFailed(errors.Fatalf("--add-file %v: is in the backup already: give a path that isn't, or exclude it", p))
}

// addedFailed keeps the first --add-file error for Snapshot to return:
// once it cancels the backup, a blob save in flight fails with "context
// canceled", and that error, not this one, would end the backup.  The
// goroutine that walks the targets calls it, and the tree saver's.
func (arch *Archiver) addedFailed(err error) error {
	arch.addedMu.Lock()
	defer arch.addedMu.Unlock()
	if arch.addedErr == nil {
		arch.addedErr = err
	}
	return err
}

// firstAddedErr is the first --add-file error, or nil.
func (arch *Archiver) firstAddedErr() error {
	arch.addedMu.Lock()
	defer arch.addedMu.Unlock()
	return arch.addedErr
}

// treeSaverError is the tree saver's error handler: arch.Error's, but a
// file it couldn't save whose name (the file saver's target) is an
// --add-file FILE fails the backup, so no snapshot is saved without it.
// arch.Error (the backup command's warns, and goes on) would leave it out.
// A file of the backup's own of that name fails it too: it is FILE.
func (arch *Archiver) treeSaverError(item string, err error) error {
	if arch.addedFiles[item] && !errors.Is(err, context.Canceled) {
		return arch.addedFailed(errors.Fatalf("--add-file: can't read %v: %v", item, err))
	}
	if arch.Error == nil {
		return err
	}
	return arch.Error(item, err)
}

// checkAddedPlaced fails when an --add-file PATH didn't get into the
// snapshot: a directory on its way is in the backup and isn't one.
func (arch *Archiver) checkAddedPlaced() error {
	var missing []string
	for p, placed := range arch.addedPlaced {
		if !placed {
			missing = append(missing, p)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Strings(missing)
	return arch.addedFailed(errors.Fatalf("--add-file %v: not added: a directory on its way is in the backup and isn't a directory (or was left out by an error)", strings.Join(missing, ", ")))
}

// saveAdded saves what --add-file puts at name in the directory snPath: a
// file it adds, read whole (never taken from the parent snapshot), or a
// directory it makes, with what goes in it.
func (arch *Archiver) saveAdded(ctx context.Context, snPath, name string) (futureNode, error) {
	e := arch.added[snPath][name]
	snItem := join(snPath, name)
	start := time.Now()
	if e.file != "" {
		return arch.saveAddedFile(ctx, snItem, e.file, start)
	}

	names := arch.addedNames(snItem)
	nodes := make([]futureNode, 0, len(names))
	for _, n := range names {
		fn, err := arch.saveAdded(ctx, snItem, n)
		if err != nil {
			return futureNode{}, err
		}
		nodes = append(nodes, fn)
	}
	t := e.owner.ModTime
	node := &data.Node{
		Name:       name,
		Type:       data.NodeTypeDir,
		Mode:       addedDirMode,
		ModTime:    t,
		AccessTime: t,
		ChangeTime: t,
		UID:        e.owner.UID,
		GID:        e.owner.GID,
		User:       e.owner.User,
		Group:      e.owner.Group,
	}
	return arch.treeSaver.Save(ctx, snItem, "", node, nodes, func(n *data.Node, is ItemStats) {
		arch.trackItem(snItem+"/", nil, n, is, time.Since(start))
	}), nil
}

// saveAddedFile saves file, an --add-file FILE, at snItem.
func (arch *Archiver) saveAddedFile(ctx context.Context, snItem, file string, start time.Time) (futureNode, error) {
	// Its errors go through addedFailed, so the backup ends with them,
	// not with the "context canceled" of what they stopped.
	meta, err := arch.FS.OpenFile(file, fs.O_NOFOLLOW, true)
	if err != nil {
		return futureNode{}, arch.addedFailed(errors.Fatalf("--add-file: can't read %v: %v", file, err))
	}
	fail := func(err error) (futureNode, error) {
		_ = meta.Close()
		return futureNode{}, arch.addedFailed(err)
	}
	// Its lstat, then (as save does) the open file's fstat: a regular file
	// both times, so nothing else is opened, and no FIFO blocks.
	for i := 0; i < 2; i++ {
		if i == 1 {
			if err := meta.MakeReadable(); err != nil {
				return fail(errors.Fatalf("--add-file: can't read %v: %v", file, err))
			}
		}
		fi, err := meta.Stat()
		if err != nil {
			return fail(errors.Fatalf("--add-file: can't read %v: %v", file, err))
		}
		if !fi.Mode.IsRegular() {
			return fail(errors.Fatalf("--add-file: %v isn't a regular file (a symbolic link isn't followed)", file))
		}
	}
	arch.addedPlaced[snItem] = true
	// Save closes the file.
	return arch.fileSaver.Save(ctx, snItem, file, meta, func() {
		arch.StartFile(snItem)
	}, func() {
		arch.trackItem(snItem, nil, nil, ItemStats{}, 0)
	}, func(node *data.Node, stats ItemStats) {
		arch.trackItem(snItem, nil, node, stats, time.Since(start))
	}), nil
}
