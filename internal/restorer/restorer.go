package restorer

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/debug"
	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/fs"
	"github.com/restic/restic/internal/restic"

	"golang.org/x/sync/errgroup"
)

// Restorer is used to restore a snapshot to a directory.
type Restorer struct {
	repo restic.Repository
	sn   *data.Snapshot
	opts Options

	fileList map[string]bool
	// fileFlags are the files to set file flags and ZFS DOS flags on,
	// last; see RestoreTo.
	fileFlags []fileFlags
	// fileFlagsLinked are the hard-linked files among them, by the inode
	// and device in the snapshot: flags belong to the file, not each name,
	// and an immutable file (on illumos) refuses having them set again.
	fileFlagsLinked map[[2]uint64]bool
	// pendingDirs are the directories, outermost first, above the node
	// the first pass is at that aren't selected themselves but may have
	// selected entries (--include): see ensureParents.
	pendingDirs []pendingDir
	// clearedXFS are the directories, by target, whose XFS options came
	// off before the restore put entries in them (clearXFSOptions), with
	// those they had, for the late pass to put back where their nodes have
	// none.  The late pass takes each it sets the options of; the rest get
	// theirs back as they were (putBackClearedXFS).
	clearedXFS map[string]data.XFSOptions
	// untouchedDirs are the directories, by target, with their nodes, that
	// were there already and that the restore hasn't changed yet: they
	// keep their restricting flags and XFS options until it does
	// (changeDir).
	untouchedDirs map[string]*data.Node
	// replacedLinks are the files with other names, by device and inode,
	// a name of which the restore removed or renamed another file over,
	// clearing their restricting flags for that: they were the restore's
	// to manage, and --delete clears them again for an unexpected name of
	// such a file (removeUnexpected).  All are noted before the second
	// pass, which runs --delete, leaves a directory: what it replaces
	// itself goes first (removeReplacedEarly).  A bcachefs snapshot can
	// share the device and inode numbers of its origin's files, so a name
	// there of another file may count too: --delete removes it all the
	// same, only past its restricting flags.
	replacedLinks map[[2]uint64]struct{}
	// warned are the warnings given once per restore, by key, with the
	// number of times each came up; see warnAbout.
	warnedMu sync.Mutex
	warned   map[string]*onceWarning
	warnKeys []string

	Error func(location string, err error) error
	Warn  func(message string)
	Info  func(message string)
	// SelectFilter determines whether the item is selectedForRestore or whether a childMayBeSelected.
	// selectedForRestore must not depend on isDir as `removeUnexpectedFiles` always passes false to isDir.
	SelectFilter func(item string, isDir bool) (selectedForRestore bool, childMayBeSelected bool)

	XattrSelectFilter func(xattrName string) (xattrSelectedForRestore bool)

	// TargetNode, when restoring a subfolder of a snapshot ("ID:subfolder"),
	// is the subfolder's own node, whose metadata the target directory gets
	// when the restore creates it or finds it fresh (freshTarget: holding
	// only the entries mkfs makes, such as lost+found, and file systems
	// mounted below it): the root of a new file system would
	// otherwise keep mkfs's defaults and no SELinux label.  A target with
	// files or other entries keeps its own owner,
	// mode, timestamps, extended attributes and flags, as in stock restic
	// (targetNode), but with Options.Exact or Options.TargetMetadata.
	TargetNode *data.Node

	// CloneSources, with Options.Exact, are files restored elsewhere on the
	// target's file system whose contents a file the restore would write
	// may be cloned from instead (--clone-from).
	CloneSources *CloneSources
	clonedFiles  uint64
	clonedBytes  uint64
	// notCloned is how many weren't, as their source hadn't their contents,
	// firstNotCloned the location of the first (warnNotCloned).
	notCloned      uint64
	firstNotCloned string
	// unbroken are the files, by location, whose hard link --exact
	// couldn't break, left as they are (markUnbroken).
	unbroken map[string]struct{}
	// labelsKept are the SELinux labels --exact was refused to remove
	// (removeLabel).
	labelsKept labelsKept
}

var restorerAbortOnAllErrors = func(_ string, err error) error { return err }

type Options struct {
	DryRun          bool
	Sparse          bool
	Progress        ProgressReporter
	Overwrite       OverwriteBehavior
	Delete          bool
	OwnershipByName bool
	// BackOtter: Exact makes a target that is there already exactly the
	// snapshot, writing only what differs (exact.go): it implies Delete and
	// OverwriteAlways (every existing file's contents verified, blob by
	// blob); an existing file with other names gets a name of its own
	// first, unless its names are already exactly the snapshot's hard
	// links; an entry whose metadata already matches is left untouched, a
	// special file that is the same too; the target gets TargetNode's
	// metadata.  As rustic-bko's restore --exact.
	Exact bool
	// BackOtter: TargetMetadata gives the target TargetNode's metadata, set
	// last, even when it isn't fresh (rustic-bko's --target-metadata).
	TargetMetadata bool
}

type OverwriteBehavior int

// Constants for different overwrite behavior
const (
	OverwriteAlways OverwriteBehavior = iota
	// OverwriteIfChanged is like OverwriteAlways except that it skips restoring the content
	// of files with matching size&mtime. Metadata is always restored.
	OverwriteIfChanged
	OverwriteIfNewer
	OverwriteNever
	OverwriteInvalid
)

// Set implements the method needed for pflag command flag parsing.
func (c *OverwriteBehavior) Set(s string) error {
	switch s {
	case "always":
		*c = OverwriteAlways
	case "if-changed":
		*c = OverwriteIfChanged
	case "if-newer":
		*c = OverwriteIfNewer
	case "never":
		*c = OverwriteNever
	default:
		*c = OverwriteInvalid
		return fmt.Errorf("invalid overwrite behavior %q, must be one of (always|if-changed|if-newer|never)", s)
	}

	return nil
}

func (c *OverwriteBehavior) String() string {
	switch *c {
	case OverwriteAlways:
		return "always"
	case OverwriteIfChanged:
		return "if-changed"
	case OverwriteIfNewer:
		return "if-newer"
	case OverwriteNever:
		return "never"
	default:
		return "invalid"
	}

}
func (c *OverwriteBehavior) Type() string {
	return "behavior"
}

// NewRestorer creates a restorer preloaded with the content from the snapshot id.
func NewRestorer(repo restic.Repository, sn *data.Snapshot, opts Options) *Restorer {
	opts.Progress = progressOrNoop(opts.Progress)
	if opts.Exact {
		opts.Delete = true
		opts.Overwrite = OverwriteAlways
	}
	r := &Restorer{
		repo:              repo,
		opts:              opts,
		fileList:          make(map[string]bool),
		Error:             restorerAbortOnAllErrors,
		SelectFilter:      func(string, bool) (bool, bool) { return true, true },
		XattrSelectFilter: func(string) bool { return true },
		sn:                sn,
	}

	return r
}

type treeVisitor struct {
	enterDir  func(node *data.Node, target, location string) error
	visitNode func(node *data.Node, target, location string) error
	// 'entries' contains all files the snapshot contains for this node. This also includes files
	// ignored by the SelectFilter.
	leaveDir func(node *data.Node, target, location string, entries []string) error
}

func (res *Restorer) sanitizeError(location string, err error) error {
	switch err {
	case nil, context.Canceled, context.DeadlineExceeded:
		// Context errors are permanent.
		return err
	default:
		return res.Error(location, err)
	}
}

// traverseTree traverses a tree from the repo and calls treeVisitor.
// target is the path in the file system, location within the snapshot.
func (res *Restorer) traverseTree(ctx context.Context, target string, treeID restic.ID, visitor treeVisitor) error {
	location := string(filepath.Separator)

	if visitor.enterDir != nil {
		err := res.sanitizeError(location, visitor.enterDir(nil, target, location))
		if err != nil {
			return err
		}
	}
	childFilenames, hasRestored, err := res.traverseTreeInner(ctx, target, location, treeID, visitor)
	if err != nil {
		return err
	}
	if hasRestored && visitor.leaveDir != nil {
		err = res.sanitizeError(location, visitor.leaveDir(nil, target, location, childFilenames))
	}

	return err
}

func (res *Restorer) traverseTreeInner(ctx context.Context, target, location string, treeID restic.ID, visitor treeVisitor) (filenames []string, hasRestored bool, err error) {
	debug.Log("%v %v %v", target, location, treeID)
	tree, err := data.LoadTree(ctx, res.repo, treeID)
	if err != nil {
		debug.Log("error loading tree %v: %v", treeID, err)
		// the expected directory content is unknown, force disable deletion
		// to avoid removing existing files
		res.opts.Delete = false
		return nil, hasRestored, res.sanitizeError(location, err)
	}

	if res.opts.Delete {
		filenames = make([]string, 0)
	}

	// Track the previous node name to enforce the ordering invariant that
	// tree writers guarantee: names must be strictly increasing. Trees
	// with duplicate or out-of-order names must be rejected, otherwise a
	// symlink and a directory sharing a name could make restore write
	// through the symlink to files outside the restore target.
	lastName := ""
	for item := range tree {
		if item.Error != nil {
			debug.Log("error iterating tree %v: %v", treeID, item.Error)
			// the expected directory content is incomplete, force disable deletion
			// to avoid removing existing files
			res.opts.Delete = false
			return nil, hasRestored, res.sanitizeError(location, item.Error)
		}
		node := item.Node

		if node.Name <= lastName {
			err := fmt.Errorf("node %q, last %q in tree %v: %w", node.Name, lastName, treeID, data.ErrTreeNotOrdered)
			err = res.sanitizeError(location, err)
			if err != nil {
				return nil, hasRestored, err
			}
			continue
		}
		lastName = node.Name

		if ctx.Err() != nil {
			return nil, hasRestored, ctx.Err()
		}

		if res.opts.Delete {
			// just track all files included in the tree node to simplify the control flow.
			// tracking too many files does not matter except for a slightly elevated memory usage
			filenames = append(filenames, node.Name)
		}

		// ensure that the node name does not contain anything that refers to a
		// top-level directory.
		nodeName := filepath.Base(filepath.Join(string(filepath.Separator), node.Name))
		if nodeName != node.Name {
			debug.Log("node %q has invalid name %q", node.Name, nodeName)
			err := res.sanitizeError(location, errors.Errorf("invalid child node name %s", node.Name))
			if err != nil {
				return nil, hasRestored, err
			}
			// force disable deletion to prevent unexpected behavior
			res.opts.Delete = false
			continue
		}

		nodeTarget := filepath.Join(target, nodeName)
		nodeLocation := filepath.Join(location, nodeName)

		if target == nodeTarget || !fs.HasPathPrefix(target, nodeTarget) {
			debug.Log("target: %v %v", target, nodeTarget)
			debug.Log("node %q has invalid target path %q", node.Name, nodeTarget)
			err := res.sanitizeError(nodeLocation, errors.New("node has invalid path"))
			if err != nil {
				return nil, hasRestored, err
			}
			// force disable deletion to prevent unexpected behavior
			res.opts.Delete = false
			continue
		}

		// sockets cannot be restored
		if node.Type == data.NodeTypeSocket {
			continue
		}

		selectedForRestore, childMayBeSelected := res.SelectFilter(nodeLocation, node.Type == data.NodeTypeDir)
		debug.Log("SelectFilter returned %v %v for %q", selectedForRestore, childMayBeSelected, nodeLocation)

		if selectedForRestore {
			hasRestored = true
		}

		if node.Type == data.NodeTypeDir {
			if node.Subtree == nil {
				return nil, hasRestored, errors.Errorf("Dir without subtree in tree %v", treeID.Str())
			}

			if selectedForRestore && visitor.enterDir != nil {
				err = res.sanitizeError(nodeLocation, visitor.enterDir(node, nodeTarget, nodeLocation))
				if err != nil {
					return nil, hasRestored, err
				}
			}

			// keep track of restored child status
			// so metadata of the current directory are restored on leaveDir
			childHasRestored := false
			var childFilenames []string

			if childMayBeSelected {
				pending := !selectedForRestore
				if pending {
					res.pendingDirs = append(res.pendingDirs, pendingDir{target: nodeTarget, location: nodeLocation, node: node})
				}
				childFilenames, childHasRestored, err = res.traverseTreeInner(ctx, nodeTarget, nodeLocation, *node.Subtree, visitor)
				if pending {
					res.pendingDirs = res.pendingDirs[:len(res.pendingDirs)-1]
				}
				err = res.sanitizeError(nodeLocation, err)
				if err != nil {
					return nil, hasRestored, err
				}
				// inform the parent directory to restore parent metadata on leaveDir if needed
				if childHasRestored {
					hasRestored = true
				}
			}

			// metadata need to be restore when leaving the directory in both cases
			// selected for restore or any child of any subtree have been restored
			if (selectedForRestore || childHasRestored) && visitor.leaveDir != nil {
				err = res.sanitizeError(nodeLocation, visitor.leaveDir(node, nodeTarget, nodeLocation, childFilenames))
				if err != nil {
					return nil, hasRestored, err
				}
			}

			continue
		}

		if selectedForRestore {
			err = res.sanitizeError(nodeLocation, visitor.visitNode(node, nodeTarget, nodeLocation))
			if err != nil {
				return nil, hasRestored, err
			}
		}
	}

	return filenames, hasRestored, nil
}

func (res *Restorer) restoreNodeTo(node *data.Node, target, location string) error {
	// BackOtter: under --exact, a special file that is already the same (a
	// symbolic link to the same target) stays, and so stays shared; it loses
	// its restricting flags only if its metadata differs
	// (restoreNodeMetadataTo).  Anything else in the way loses those that
	// refuse its removal first, where the node says what they are, which
	// its other names get back (removeInTheWay); the late flags pass sets
	// the node's.
	if !res.opts.DryRun && !res.keptSpecial(node, target) {
		debug.Log("restoreNode %v %v %v", node.Name, target, location)
		if _, err := res.removeInTheWay(node, target, location); err != nil {
			return errors.Wrap(err, "RemoveNode")
		}

		err := fs.NodeCreateAt(node, target)
		if err != nil {
			debug.Log("node.CreateAt(%s) error %v", target, err)
			return err
		}
	}

	res.opts.Progress.AddProgress(location, ActionOtherRestored, 0, 0)
	return res.restoreNodeMetadataTo(node, target, location)
}

func (res *Restorer) restoreNodeMetadataTo(node *data.Node, target, location string) error {
	if res.opts.DryRun {
		return nil
	}
	// BackOtter: under --exact, an entry whose metadata already matches is
	// left untouched, its restricting flags too: setting it again would
	// change its inode (the change time), which a btrfs snapshot then no
	// longer shares.  A directory whose XFS options came off before its
	// entries went in (and so doesn't match where its node has them) gets
	// back those it had (putBackClearedXFS).  Any other loses the flags
	// that would refuse its metadata (clearRestrictingFlags), if they
	// haven't come off already; the late flags pass sets the node's.
	if res.opts.Exact && res.metadataMatches(node, target) {
		debug.Log("metadata already matches: %v", target)
		return nil
	}
	res.clearRestrictingFlags(node, target)
	// BackOtter: a node without an illumos ACL had the one its mode gives, in
	// a snapshot that has every other: the file's own comes off first.
	aclRefused := !res.sn.MayLackACLs() && fs.ClearACLs(node, target)
	debug.Log("restoreNodeMetadata %v %v %v", node.Name, target, location)
	err := fs.NodeRestoreMetadata(node, target, res.Warn, res.XattrSelectFilter, res.opts.OwnershipByName)
	if aclRefused {
		err = errors.Join(err, fs.UnreadACLs(node, target))
	}
	if err != nil {
		debug.Log("node.RestoreMetadata(%s) error %v", target, err)
		err = res.warnAboutAll(location, err)
	}
	err = errors.Join(err, res.removeLabel(node, target, location))
	// BackOtter: a node without a project ID in a snapshot from BackOtter
	// had project ID 0; in another, the file keeps the one it has (one it
	// inherited from its directory on bcachefs), as in stock restic.
	if _, ok, _ := node.ProjectID(); !ok && res.sn.FromBackOtter() {
		fs.RestoreZeroProjectID(target, node.Type)
	}
	flags, hasFlags := res.nodeFileFlags(node, location)
	dosFlags, hasDosFlags := res.nodeZFSDosFlags(node, location)
	fatAttrs, hasFatAttrs := res.nodeFATAttributes(node, location)
	xfsOpts, hasXfsOpts := res.nodeXFSOptions(node, location)
	// BackOtter: a directory whose XFS options came off before its entries
	// went in (clearXFSOptions) gets those it had back, last, where its
	// node has none.  It stays in clearedXFS until the late pass sets them
	// (restoreFileFlags): a restore that stops before puts them back.
	if had, ok := res.clearedXFS[target]; ok && !hasXfsOpts {
		xfsOpts, hasXfsOpts = had, true
	}
	if (hasFlags || hasDosFlags || hasFatAttrs || hasXfsOpts) && !res.flagsQueued(node) {
		res.fileFlags = append(res.fileFlags, fileFlags{
			target: target, location: location, typ: node.Type,
			flags: flags, hasFlags: hasFlags,
			dosFlags: dosFlags, hasDosFlags: hasDosFlags,
			fatAttrs: fatAttrs, hasFatAttrs: hasFatAttrs,
			xfsOpts: xfsOpts, hasXfsOpts: hasXfsOpts,
			compression: res.btrfsCompression(node),
		})
	}
	return err
}

// nodeFlagsKnown tells whether the restore knows node's file flags: the node
// has them (fs.NodeFileFlags), or the snapshot is from BackOtter, whose
// nodes record every file's flags, so that one without them had none
// (data.Snapshot.FromBackOtter).  A node without flags in another snapshot
// (stock restic's, stock rustic's) says nothing about them.
func (res *Restorer) nodeFlagsKnown(node *data.Node) bool {
	if res.sn.FromBackOtter() {
		return true
	}
	_, ok, _ := fs.NodeFileFlags(node)
	return ok
}

// clearRestrictingFlags clears the flags of the file at target, which the
// restore is about to rewrite, put entries in or give metadata to, that
// would refuse that (fs.ClearRestrictingFlags), but only where the restore
// knows node's flags (nodeFlagsKnown), so that the late flags pass gives
// the file those it should have.  Otherwise the file keeps its flags, and
// what the restore does next fails as in stock restic, with the error.
// Never for what --delete removes (but see removeUnexpected).  What the
// restore removes the name of goes through clearRestrictingFlagsHeld.
func (res *Restorer) clearRestrictingFlags(node *data.Node, target string) {
	if node != nil && res.nodeFlagsKnown(node) {
		fs.ClearRestrictingFlags(target)
	}
}

// clearRestrictingFlagsHeld is clearRestrictingFlags for what the restore
// is about to remove the name of, or rename another file over (replace it,
// link over it, break its hard link): putBack, once that is done or has
// failed, sets the flags it cleared again on the file it was, through a
// descriptor held open since (fs.ClearRestrictingFlagsHeld), so that the
// file's other names, outside the target too, keep them.  It must be
// called, with whether the name is gone; a file with other names whose
// name is gone is noted in replacedLinks, for --delete.
func (res *Restorer) clearRestrictingFlagsHeld(node *data.Node, target string) (putBack func(gone bool) error) {
	if node == nil || !res.nodeFlagsKnown(node) {
		return func(bool) error { return nil }
	}
	id, linked := linkedFileID(target)
	held := clearFlagsHeld(target)
	return func(gone bool) error {
		if gone && linked {
			if res.replacedLinks == nil {
				res.replacedLinks = make(map[[2]uint64]struct{})
			}
			res.replacedLinks[id] = struct{}{}
		}
		return held()
	}
}

// linkedFileID returns the device and inode of what is at path, and
// whether it is a file (not a directory) with other names.
func linkedFileID(path string) ([2]uint64, bool) {
	fi, err := fs.Lstat(path)
	if err != nil || fi.IsDir() {
		return [2]uint64{}, false
	}
	return fileID(fi), fs.ExtendedStat(fi).Links > 1
}

// fileID returns the device and inode of the file fi describes.
func fileID(fi os.FileInfo) [2]uint64 {
	ext := fs.ExtendedStat(fi)
	return [2]uint64{ext.DeviceID, ext.Inode}
}

// removeInTheWay removes what is at target, in the way of node, which the
// restore replaces: it loses the restricting flags that would refuse that
// first, where node says what they are, and a file with other names gets
// them back once this name is gone (clearRestrictingFlagsHeld).  It tells
// whether target is gone: removed, or nothing was there.  A removal that
// fails is the error.  That the flags can't be put back is an error for
// location, reported (sanitizeError), and the restore goes on, unless the
// report stops it: then target is gone, and the error is the report's.
func (res *Restorer) removeInTheWay(node *data.Node, target, location string) (gone bool, err error) {
	res.changeDir(filepath.Dir(target))
	putBack := res.clearRestrictingFlagsHeld(node, target)
	err = fs.Remove(target)
	gone = err == nil || errors.Is(err, os.ErrNotExist)
	perr := putBack(gone)
	if perr != nil {
		perr = fmt.Errorf("restricting flags not put back on its other names: %w", perr)
	}
	if !gone {
		if perr != nil {
			err = errors.Join(err, perr)
		}
		return false, err
	}
	if perr != nil {
		return true, res.sanitizeError(location, perr)
	}
	return true, nil
}

// noteUntouchedDir notes that the directory at target, with node node (nil
// for the target itself when it keeps its own metadata), was there already:
// it keeps its restricting flags and XFS options until the restore changes
// it (changeDir), or gives it its metadata.
func (res *Restorer) noteUntouchedDir(target string, node *data.Node) {
	if res.opts.DryRun {
		return
	}
	if res.untouchedDirs == nil {
		res.untouchedDirs = make(map[string]*data.Node)
	}
	res.untouchedDirs[target] = node
}

// changeDir readies the directory at dir, which the restore is about to
// create, remove or rename an entry in, if it was there already and hasn't
// been changed yet (noteUntouchedDir): it loses the restricting flags that
// would refuse that, where its node says what they are
// (clearRestrictingFlags), and its XFS options, so that the entries the
// restore makes in it inherit none of them (clearXFSOptions); the late
// pass gives it its node's.  A directory the restore leaves unchanged, and
// whose metadata already match under --exact, keeps them, and its inode
// its change time.
func (res *Restorer) changeDir(dir string) {
	node, ok := res.untouchedDirs[dir]
	if !ok {
		return
	}
	delete(res.untouchedDirs, dir)
	res.clearRestrictingFlags(node, dir)
	res.clearXFSOptions(dir)
}

// metadataOnly is a regular file whose contents are right already: the
// restore only gives it its metadata.  BackOtter: in a snapshot from
// BackOtter, a file not marked unix.sparse had no holes at backup, so one
// with holes now (a swap file from an interrupted restore, holes punched
// since) gets them filled, unless --sparse.  A stock snapshot says nothing
// about holes: such a file keeps them, as in stock restic.  Holes are
// decided as a backup decides them (S3, fs.HasHolesToFill: read-only); only
// a file with holes is opened for writing.  It is reported as updated when
// it got blocks (or, with --dry-run, would get them), else as unchanged; a
// failure is a warning, and a file that got blocks all the same (a partial
// fill before ENOSPC) is reported as updated.
func (res *Restorer) metadataOnly(node *data.Node, target, location string, sparse bool) {
	if res.opts.Sparse || sparse || !res.sn.FromBackOtter() || node.Size == 0 {
		res.opts.Progress.AddSkippedFile(location, node.Size)
		return
	}
	var filled bool
	if res.opts.DryRun {
		filled = fs.HasHolesToFill(target, int64(node.Size))
	} else {
		// One to fill loses the flags that would refuse that first.
		if fs.HasHolesToFill(target, int64(node.Size)) {
			res.clearRestrictingFlags(node, target)
		}
		var err error
		filled, err = fs.FillHoles(target, int64(node.Size))
		if err != nil {
			res.warn(fmt.Sprintf("%v: holes not filled: %v", location, err))
		}
	}
	if !filled {
		res.opts.Progress.AddSkippedFile(location, node.Size)
		return
	}
	res.opts.Progress.AddFile(node.Size)
	res.opts.Progress.AddProgress(location, ActionFileUpdated, node.Size, node.Size)
}

// nodeFATAttributes returns the FAT attributes node holds for this OS, and
// whether it holds them, warning once about malformed ones (which are none).
func (res *Restorer) nodeFATAttributes(node *data.Node, location string) (uint32, bool) {
	attrs, ok, err := fs.NodeFATAttributes(node)
	if err != nil {
		res.warnAbout(location, err)
	}
	return attrs, ok
}

// nodeXFSOptions returns the XFS options node holds for this OS, and whether
// it holds them, warning once about malformed ones (which are none).
func (res *Restorer) nodeXFSOptions(node *data.Node, location string) (data.XFSOptions, bool) {
	opts, ok, err := fs.NodeXFSOptions(node)
	if err != nil {
		res.warnAbout(location, err)
	}
	return opts, ok
}

// nodeFileFlags returns the file flags node holds for this OS, and whether
// it holds any, warning once about malformed ones (which are none).
func (res *Restorer) nodeFileFlags(node *data.Node, location string) (uint32, bool) {
	flags, ok, err := fs.NodeFileFlags(node)
	if err != nil {
		res.warnAbout(location, err)
	}
	return flags, ok
}

// nodeZFSDosFlags returns the ZFS DOS flags node holds for this OS, and
// whether it holds them, warning once about malformed ones (which are none).
func (res *Restorer) nodeZFSDosFlags(node *data.Node, location string) (uint64, bool) {
	flags, ok, err := fs.NodeZFSDosFlags(node)
	if err != nil {
		res.warnAbout(location, err)
	}
	return flags, ok
}

// nodeSparse tells whether node is a file that had holes when it was backed
// up, warning once about a malformed marker (which is none).
func (res *Restorer) nodeSparse(node *data.Node, location string) bool {
	sparse, err := node.Sparse()
	if err != nil {
		res.warnAbout(location, err)
	}
	return sparse
}

// btrfsCompression returns node's btrfs.compression extended attribute,
// when it has one and the restore sets it, for RestoreFileFlags to set again
// after the flags; nil otherwise.
func (res *Restorer) btrfsCompression(node *data.Node) []byte {
	const name = "btrfs.compression"
	if !res.XattrSelectFilter(name) {
		return nil
	}
	for _, attr := range node.ExtendedAttributes {
		if attr.Name == name {
			return append([]byte{}, attr.Value...)
		}
	}
	return nil
}

// warnUnread warns that node, a regular file restored at location, is
// restored empty when the backup couldn't read its contents (av_quarantined
// kept the file closed), with their size then, and tells whether it is.
// Not an error: the file comes back as it was otherwise, its system
// attributes, av_quarantined among them, last as always.
func (res *Restorer) warnUnread(node *data.Node, location string) bool {
	size, ok, err := node.UnreadSize()
	if err != nil {
		res.warnAbout(location, err)
		return false
	}
	if ok {
		res.warn(fmt.Sprintf("%v: contents were not backed up (av_quarantined at backup, %d bytes)", location, size))
	}
	return ok
}

// onceWarning is a warning given once per restore: its text without the
// path, the location it was given for, and how often it came up (when that
// is counted).
type onceWarning struct {
	text, first string
	count       int
}

// warnAboutAll gives the warnings in err (fs.IsWarning) and returns the rest.
func (res *Restorer) warnAboutAll(location string, err error) error {
	rest, warnings := fs.SplitWarnings(err)
	for _, w := range warnings {
		res.warnAbout(location, w)
	}
	return rest
}

// warnAbout gives the warning err for location.  Metadata the target file
// system doesn't support (fs.UnsupportedError) is a warning once per
// attribute and bits, with the number of files at the end (warnTotals), and
// a malformed attribute (data.MalformedAttributeError) once per attribute,
// as is a SID idmap couldn't map (fs.SIDWarning), with the number of files.
// None is an error: the restore succeeds.  Other warnings (fs.FlagsWarning)
// are given every time.
func (res *Restorer) warnAbout(location string, err error) {
	var unsupported *fs.UnsupportedError
	var sid *fs.SIDWarning
	var malformed *data.MalformedAttributeError
	var key, text, msg string
	counted := false
	switch {
	case errors.As(err, &unsupported):
		text = fmt.Sprintf("%v", unsupported.Attr)
		if unsupported.Bits != 0 {
			text = fmt.Sprintf("%v %#x", unsupported.Attr, unsupported.Bits)
		}
		text += " not supported by the target file system"
		key, counted = text, true
		msg = fmt.Sprintf("%v: %v: %v", location, text, unsupported.Err)
	case errors.As(err, &sid):
		text = fmt.Sprintf("%v: SIDs not mapped by idmap, nobody (60001) used", sid.Attr)
		key, counted = text, true
		msg = fmt.Sprintf("%v: %v: %v: %v", location, text, sid.SID, sid.Err)
	case errors.As(err, &malformed):
		text = fmt.Sprintf("ignoring malformed %v", malformed.Attr)
		key = text
		msg = fmt.Sprintf("ignoring %v of %v: %v", malformed.Attr, location, malformed.Err)
	default:
		res.warn(err.Error())
		return
	}

	res.warnedMu.Lock()
	w, ok := res.warned[key]
	if !ok {
		if res.warned == nil {
			res.warned = make(map[string]*onceWarning)
		}
		w = &onceWarning{text: text, first: location}
		res.warned[key] = w
		res.warnKeys = append(res.warnKeys, key)
	}
	if counted {
		w.count++
	}
	res.warnedMu.Unlock()
	if !ok {
		res.warn(msg)
	}
}

// warnTotals gives the number of files each warning given once came up for,
// where that was more than one.
func (res *Restorer) warnTotals() {
	res.warnedMu.Lock()
	defer res.warnedMu.Unlock()
	for _, key := range res.warnKeys {
		if w := res.warned[key]; w.count > 1 {
			res.warn(fmt.Sprintf("%v: %d files in all, the first %v", w.text, w.count, w.first))
		}
	}
	res.warned, res.warnKeys = nil, nil
}

func (res *Restorer) warn(msg string) {
	if res.Warn == nil {
		debug.Log("warning: %v", msg)
		return
	}
	res.Warn(msg)
}

// flagsQueued tells whether node is another name of a hard-linked file whose
// flags are already queued, and notes it if not.
func (res *Restorer) flagsQueued(node *data.Node) bool {
	if node.Type != data.NodeTypeFile || node.Links <= 1 {
		return false
	}
	key := [2]uint64{node.Inode, node.DeviceID}
	if res.fileFlagsLinked[key] {
		return true
	}
	if res.fileFlagsLinked == nil {
		res.fileFlagsLinked = make(map[[2]uint64]bool)
	}
	res.fileFlagsLinked[key] = true
	return false
}

// fileFlags is a file whose file flags, ZFS DOS flags or both the restorer
// sets once it has finished with every file.
type fileFlags struct {
	target, location string
	typ              data.NodeType
	flags            uint32
	hasFlags         bool
	dosFlags         uint64
	hasDosFlags      bool
	fatAttrs         uint32 // linux.fat_attrs
	hasFatAttrs      bool
	xfsOpts          data.XFSOptions // linux.xfs_options
	hasXfsOpts       bool
	compression      []byte // btrfs.compression, to set again after the flags
}

// restoreFileFlags sets the file flags noted while restoring metadata.  They
// come last: an immutable file refuses new hard links, timestamps and
// permissions, an immutable directory new entries, and an append-only file
// its contents.  ZFS DOS flags go on just before: a readonly file refuses
// writes, a nounlink one renames, any write sets archive again, and setting
// them needs no privilege while immutable and append-only don't change.
// FAT attributes and XFS options go there too, for the same reasons: a
// write sets FAT's archive again, and both are set through the file itself,
// which an immutable file refuses.
func (res *Restorer) restoreFileFlags() error {
	for _, f := range res.fileFlags {
		if f.hasFatAttrs {
			debug.Log("restoreFATAttributes %v %#x", f.target, f.fatAttrs)
			if err := fs.RestoreFATAttributes(f.target, f.typ, f.fatAttrs); err != nil {
				if err := res.sanitizeError(f.location, res.warnAboutAll(f.location, err)); err != nil {
					return err
				}
			}
		}
		if f.hasXfsOpts {
			// BackOtter: a directory's options, cleared before its
			// entries went in or not, are the node's or those it had.
			if f.typ == data.NodeTypeDir {
				delete(res.clearedXFS, f.target)
			}
			debug.Log("restoreXFSOptions %v %+v", f.target, f.xfsOpts)
			if err := fs.RestoreXFSOptions(f.target, f.typ, f.xfsOpts); err != nil {
				if err := res.sanitizeError(f.location, res.warnAboutAll(f.location, err)); err != nil {
					return err
				}
			}
		}
		if f.hasDosFlags {
			debug.Log("restoreZFSDosFlags %v %#x", f.target, f.dosFlags)
			if err := fs.RestoreZFSDosFlags(f.target, f.typ, f.dosFlags); err != nil {
				if err := res.sanitizeError(f.location, res.warnAboutAll(f.location, err)); err != nil {
					return err
				}
			}
		}
		if !f.hasFlags {
			continue
		}
		debug.Log("restoreFileFlags %v %#x", f.target, f.flags)
		if err := fs.RestoreFileFlags(f.target, f.typ, f.flags, f.compression); err != nil {
			if err := res.sanitizeError(f.location, res.warnAboutAll(f.location, err)); err != nil {
				return err
			}
		}
	}
	res.fileFlags, res.fileFlagsLinked = nil, nil
	return nil
}

func (res *Restorer) restoreHardlinkAt(node *data.Node, target, path, location string) error {
	if !res.opts.DryRun {
		if _, err := res.removeInTheWay(node, path, location); err != nil {
			return errors.Wrap(err, "RemoveCreateHardlink")
		}
		err := fs.Link(target, path)
		if err != nil {
			return errors.WithStack(err)
		}
	}

	res.opts.Progress.AddProgress(location, ActionOtherRestored, 0, 0)
	// TODO investigate if hardlinks have separate metadata on any supported system
	return res.restoreNodeMetadataTo(node, path, location)
}

func (res *Restorer) ensureDir(target string) error {
	if res.opts.DryRun {
		return nil
	}

	fi, err := fs.Lstat(target)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("failed to check for directory: %w", err)
	}
	if err == nil && !fi.IsDir() {
		// try to cleanup unexpected file
		if err := fs.Remove(target); err != nil {
			return fmt.Errorf("failed to remove stale item: %w", err)
		}
	}

	// create parent dir with default permissions
	// second pass #leaveDir restores dir metadata after visiting/restoring all children
	return fs.MkdirAll(target, 0700)
}

// prepareDirForFlags is fs.PrepareDirForFlags, replaced by tests.
var prepareDirForFlags = fs.PrepareDirForFlags

// prepareDirForOptions is fs.PrepareDirForOptions, replaced by tests.
var prepareDirForOptions = fs.PrepareDirForOptions

// ensureDirWithFlags is ensureDir for a directory with node node, whose file
// flags are flags (0 for none).  When it creates the directory, or finds it
// empty, it makes those flags that a file system only changes on an empty
// directory (casefolding) what flags says at once, before anything goes in:
// it sets them, or clears them where the directory inherited them.  The
// others are set last, with restoreFileFlags.  BackOtter: on bcachefs it
// also gives the directory then its options and project ID, which bcachefs
// passes only to entries created after them (fs.PrepareDirForOptions).
// A directory that was there loses its XFS options until the late pass,
// once the restore is about to make an entry in it (changeDir), so that
// the entries it makes inherit none of them (as in one it creates, which
// gets them last): realtime inheritance would make its new regular files
// realtime, on an XFS with a realtime device, for good once they have
// data.  location is target's in the snapshot, for errors.
func (res *Restorer) ensureDirWithFlags(target, location string, node *data.Node, flags uint32) error {
	if res.opts.DryRun {
		return nil
	}
	// BackOtter: a directory that was there keeps its restricting flags
	// and XFS options until the restore changes it (changeDir), or gives
	// it its metadata.  Anything else in the way loses the flags that
	// would refuse its removal, where the node says what they are, which
	// its other names get back (removeInTheWay); the late flags pass sets
	// the node's.
	fi, err := fs.Lstat(target)
	created := errors.Is(err, os.ErrNotExist) || err == nil && !fi.IsDir()
	if err == nil && !fi.IsDir() {
		if _, err := res.removeInTheWay(node, target, location); err != nil {
			return fmt.Errorf("failed to remove stale item: %w", err)
		}
	}
	if created {
		res.changeDir(filepath.Dir(target))
	}
	if err := res.ensureDir(target); err != nil {
		return err
	}
	if !created {
		res.noteUntouchedDir(target, node)
	}
	// Linux is the only system with either (fs.PrepareDirForOptions).
	if !fs.HasDirFlagsBeforeEntries() {
		return nil
	}
	if !created {
		empty, err := fs.IsEmptyDir(target)
		if err != nil {
			debug.Log("not preparing %v for its flags: %v", target, err)
			return nil
		}
		// One whose metadata already match (--exact) has its flags
		// and options already.
		if !empty || res.opts.Exact && res.metadataMatches(node, target) {
			return nil
		}
		res.changeDir(target)
	}
	// A node without flags in a snapshot not from BackOtter says nothing
	// about casefolding: the directory keeps what it inherited, as in stock
	// restic (nodeFlagsKnown).
	var prepErr error
	if res.nodeFlagsKnown(node) {
		prepErr = prepareDirForFlags(target, flags)
	}
	prepareDirForOptions(target, node, res.XattrSelectFilter, res.sn.FromBackOtter())
	return prepErr
}

// clearXFSOptions takes the XFS options off the existing directory at
// target, which the restore is about to put entries in, so that they inherit
// none of them, and keeps those it had in clearedXFS: the late pass puts
// them back where its node has none, and putBackClearedXFS those it doesn't
// set (the target itself, which keeps its own metadata, or every one when
// the restore stops early).
func (res *Restorer) clearXFSOptions(target string) {
	if res.opts.DryRun {
		return
	}
	if had, ok := fs.ClearDirXFSOptions(target); ok {
		if res.clearedXFS == nil {
			res.clearedXFS = make(map[string]data.XFSOptions)
		}
		if _, ok := res.clearedXFS[target]; !ok {
			res.clearedXFS[target] = had
		}
	}
}

// putBackClearedXFS gives the directories left in clearedXFS the XFS
// options they had before the restore cleared them: those the late pass
// didn't set, the target itself, which keeps its own metadata, and, when
// the restore stops early (an error, a cancelled context), every one, as
// the snapshot may say nothing about them (a node without options).  Best
// effort: what fails is a warning.
func (res *Restorer) putBackClearedXFS() {
	targets := make([]string, 0, len(res.clearedXFS))
	for target := range res.clearedXFS {
		targets = append(targets, target)
	}
	sort.Strings(targets)
	for _, target := range targets {
		debug.Log("putting back XFS options %v %+v", target, res.clearedXFS[target])
		if err := fs.RestoreXFSOptions(target, data.NodeTypeDir, res.clearedXFS[target]); err != nil {
			res.warn(fmt.Sprintf("%v: XFS options not put back: %v", target, err))
		}
	}
	res.clearedXFS = nil
}

// pendingDir is a directory that isn't selected for the restore, but may
// have selected entries (--include).
type pendingDir struct {
	target, location string
	node             *data.Node
	done             bool
}

// ensureParents creates the pending directories above the node the first
// pass is at, outermost first, each with its flags (ensureDirWithFlags): an
// --include that selects only some of a directory's entries leaves it
// unselected, but it is still created, and gets its metadata at the end.
func (res *Restorer) ensureParents() error {
	for i := range res.pendingDirs {
		p := &res.pendingDirs[i]
		if p.done {
			continue
		}
		flags, _ := res.nodeFileFlags(p.node, p.location)
		if err := res.ensureDirWithFlags(p.target, p.location, p.node, flags); err != nil {
			return err
		}
		p.done = true
	}
	return nil
}

// targetNode returns the node whose metadata the target directory dst gets:
// TargetNode, the subfolder's own node when restoring "ID:subfolder", but
// only when dst is new: the restore creates it (nothing is there, which
// MkdirAll and ensureDir create), or it is a fresh directory (freshTarget):
// the root of a new file system, maybe with the new file systems of a
// bare-metal restore mounted below it, BackOtter's case.  Anything else at
// dst (a directory with files or plain directories, such as /tmp or /srv,
// or a shared one with the sticky bit or write permission for others, such
// as an empty /tmp or /dev/shm) keeps its owner, mode, times, extended
// attributes, ACLs and flags, as in stock restic, which never gives the
// target metadata.  BackOtter: but with --exact or --target-metadata, which
// give it to any directory at dst, set last (with --exact only where it
// differs).  nil when dst keeps its own.
func (res *Restorer) targetNode(dst string) *data.Node {
	if res.TargetNode == nil {
		return nil
	}
	fi, err := fs.Lstat(dst)
	if errors.Is(err, os.ErrNotExist) {
		return res.TargetNode
	}
	if err != nil || !fi.IsDir() {
		return nil
	}
	// BackOtter: --exact and --target-metadata give it to any directory.
	if res.opts.Exact || res.opts.TargetMetadata {
		return res.TargetNode
	}
	if fresh, err := freshTarget(dst); err != nil || !fresh {
		debug.Log("target %v keeps its metadata: not fresh (%v)", dst, err)
		return nil
	}
	return res.TargetNode
}

// freshTargetMaxDirs bounds the directories freshTarget looks at: a target
// with more is not taken for fresh.
const freshTargetMaxDirs = 4096

// freshTarget tells whether the directory dst is a fresh target: the root
// of a new file system, maybe with the other new file systems of a
// bare-metal restore mounted below it (/boot, /boot/efi, /home, ZFS
// datasets, btrfs subvolumes), BackOtter's case.  dst is fresh when every
// entry walking it finds (never following symbolic links) is
//
//   - one a new file system is made with (fileSystemMadeEntry: lost+found,
//     UFS's .snap and .sujournal, nilfs2's empty .nilfs), in any
//     directory, whatever a directory of them holds;
//   - a mount point: a directory whose device (st_dev) differs from its
//     parent's, walked with the same rule relative to it.  On Linux every
//     btrfs subvolume (mounted or not) and every ZFS dataset has a device
//     of its own; elsewhere each mounted file system has;
//   - a directory on the path to a mount point: one holding, at some
//     depth, only such entries and at least one mount point.
//
// So a plain directory on dst's own file system that leads to no mount
// point, even an empty one, makes dst not fresh: a freshly booted system's
// /tmp, holding only empty .X11-unix, .ICE-unix and systemd-private-*/tmp
// directories, keeps its sticky bit, owner, xattrs and ACLs, as in stock
// restic.  An empty dst is fresh; one with more than freshTargetMaxDirs
// directories is not.
//
// A dst with the sticky bit or write permission for others (sharedDir) is
// never fresh, empty or not: an empty /tmp or /dev/shm keeps its mode 1777,
// owner, xattrs and ACLs, as in stock restic.  mkfs, newfs, zfs create and
// btrfs subvolume create never make such a root.
func freshTarget(dst string) (bool, error) {
	fi, err := fs.Lstat(dst)
	if err != nil {
		return false, err
	}
	if sharedDir(fi) {
		return false, nil
	}
	budget := freshTargetMaxDirs
	fresh, _, err := freshDir(dst, fs.ExtendedStat(fi).DeviceID, &budget)
	return fresh, err
}

// freshDir walks the directory dir, on device dev, for freshTarget: fresh
// tells whether every entry in it is a file-system-made entry, a mount
// point that is fresh itself, or a directory on the path to one;
// mounts whether it holds a mount point at some depth.
func freshDir(dir string, dev uint64, budget *int) (fresh, mounts bool, err error) {
	*budget--
	if *budget < 0 {
		return false, false, nil
	}
	f, err := fs.NewLocal().OpenFile(dir, fs.O_RDONLY|fs.O_DIRECTORY|fs.O_NOFOLLOW, false)
	if err != nil {
		return false, false, err
	}
	defer func() { _ = f.Close() }()
	for {
		names, err := f.Readdirnames(64)
		for _, name := range names {
			path := filepath.Join(dir, name)
			fi, lerr := fs.Lstat(path)
			if lerr != nil {
				return false, false, lerr
			}
			if fileSystemMadeEntry(name, fi) {
				continue
			}
			if !fi.IsDir() {
				return false, false, nil
			}
			childDev := fs.ExtendedStat(fi).DeviceID
			fresh, below, err := freshDir(path, childDev, budget)
			if err != nil || !fresh {
				return false, false, err
			}
			if childDev == dev && !below {
				// a plain directory that leads to no mount point
				return false, false, nil
			}
			mounts = true
		}
		if errors.Is(err, io.EOF) || err == nil && len(names) == 0 {
			return true, mounts, nil
		}
		if err != nil {
			return false, false, err
		}
	}
}

// sharedDir tells whether the directory fi is one others share, which is
// never a fresh target: it has the sticky bit or write permission for
// others (S_ISVTX, S_IWOTH), as /tmp and /dev/shm have.  Not on Windows,
// whose permission bits Go makes up (a writable directory is 0777).
func sharedDir(fi os.FileInfo) bool {
	if runtime.GOOS == "windows" {
		return false
	}
	return fi.Mode()&os.ModeSticky != 0 || fi.Mode().Perm()&0o002 != 0
}

// fileSystemMadeEntry tells whether the entry name, fi (from lstat) is one
// a new file system is made with: a "lost+found" directory (the ext2/3/4
// family's mkfs, bcachefs format, illumos UFS's newfs) and FreeBSD UFS's
// ".snap" directory (newfs), whatever they hold; FreeBSD UFS's
// ".sujournal" regular file (newfs -j), whatever its size; and nilfs2's
// ".nilfs", an empty regular file (mkfs.nilfs2 2.0.0 to 2.2.9, as in
// Ubuntu 24.04; 2.2.10 and later make none).  rustic-bko keeps the same
// list (made_by_file_system).
func fileSystemMadeEntry(name string, fi os.FileInfo) bool {
	switch name {
	case "lost+found", ".snap":
		return fi.IsDir()
	case ".sujournal":
		return fi.Mode().IsRegular()
	case ".nilfs":
		return fi.Mode().IsRegular() && fi.Size() == 0
	}
	return false
}

// RestoreTo creates the directories and files in the snapshot below dst.
// Before an item is created, res.Filter is called.
func (res *Restorer) RestoreTo(ctx context.Context, dst string) (uint64, error) {
	restoredFileCount := uint64(0)
	var err error
	if !filepath.IsAbs(dst) {
		dst, err = filepath.Abs(dst)
		if err != nil {
			return restoredFileCount, errors.Wrap(err, "Abs")
		}
	}

	// BackOtter: the target of "ID:subfolder" gets the subfolder's own
	// metadata only if it is new (targetNode).
	targetNode := res.targetNode(dst)

	if !res.opts.DryRun {
		// ensure that the target directory exists and is actually a directory
		// Using ensureDir is too aggressive here as it also removes unexpected files
		if err := fs.MkdirAll(dst, 0700); err != nil {
			return restoredFileCount, fmt.Errorf("cannot create target directory: %w", err)
		}
	}

	// BackOtter: whatever way the restore ends, the directories whose XFS
	// options came off before their entries went in get them back.
	defer res.putBackClearedXFS()

	idx := data.NewHardlinkIndex[string]()
	filerestorer := newFileRestorer(dst, res.repo.LoadBlobsFromPack, res.repo.LookupBlob,
		res.repo.Connections(), res.opts.Sparse, res.opts.Delete, res.repo.StartWarmup, res.opts.Progress,
		res.repo.ChunkerFactory().ZeroChunk())
	filerestorer.Error = res.Error
	filerestorer.Info = res.Info

	// BackOtter: under --exact, the hard-linked files whose first name
	// is a file with other names and the right contents, by the inode and
	// device in the snapshot, in the order met.
	linkGroups := make(map[[2]uint64]*linkGroup)
	var linkGroupOrder []*linkGroup

	// BackOtter: under --delete, the files with other names in the way of
	// what the second pass replaces (removeReplacedEarly).
	var inTheWay []secondPassReplacement

	// BackOtter: the files to clone from others restored elsewhere
	// (--clone-from), cloned together (cloneQueued) once there are
	// cloneBatch, and the rest once the first pass is done.  By then a
	// file's directory is there, and nothing but the clone changes the file
	// before the second pass.
	var toClone []*fileToClone
	cloneQueued := func() error {
		toWrite, err := res.cloneFiles(ctx, toClone)
		if err != nil {
			return err
		}
		toClone = nil
		for _, f := range toWrite {
			filerestorer.addFile(f.location, f.node.Content, int64(f.node.Size), f.matches, f.sparse, f.fresh)
		}
		return nil
	}

	// writeFile gives the file node at target its contents: cloned from a
	// file restored elsewhere (--clone-from), or written by the file
	// restorer, over those of its blobs that match already (matches).
	writeFile := func(node *data.Node, target, location string, matches *fileState, sparse, unread bool) error {
		res.opts.Progress.AddFile(node.Size)
		if res.opts.DryRun {
			action := ActionFileUpdated
			if matches == nil {
				action = ActionFileRestored
			}
			// immediately mark as completed
			res.opts.Progress.AddProgress(location, action, node.Size, node.Size)
			res.trackFile(location, false)
			restoredFileCount++
			return nil
		}
		// BackOtter: a file in the way loses the flags that would refuse
		// its being rewritten, replaced or given its metadata (immutable,
		// append-only, undeletable), where its node says what they are, as
		// in rustic-bko; the late flags pass sets the node's.  One whose
		// name goes gives its other names theirs back (removeInTheWay).
		//
		// Whether the file goes into a new, empty file, which alone may
		// be written sparse: a hole in an existing one would keep its old
		// bytes.  The restorer replaces anything but a regular file.  A
		// file whose contents weren't backed up goes into a new, empty
		// one: the one there may have av_quarantined, which keeps it
		// closed to the restore too.  So does one with other names, which
		// the file restorer would replace (createFile), keeping none of
		// its blobs (verifyFile): it is removed here, so that its other
		// names, outside the target too, keep its restricting flags.
		var fresh bool
		fi, err := fs.Lstat(target)
		linked := err == nil && fi.Mode().IsRegular() && fs.ExtendedStat(fi).Links > 1
		switch {
		case linked:
			if _, err := res.removeInTheWay(node, target, location); err != nil {
				return err
			}
			fresh, matches = true, nil
		case unread:
			// One that can't be removed is written over, with the
			// error.
			gone, err := res.removeInTheWay(node, target, location)
			fresh = gone
			if !gone {
				err = res.sanitizeError(location, err)
			}
			if err != nil {
				return err
			}
		default:
			fresh = errors.Is(err, os.ErrNotExist) || err == nil && !fi.Mode().IsRegular()
			if fresh {
				res.changeDir(filepath.Dir(target))
			}
			res.clearRestrictingFlags(node, target)
			// BackOtter: under --exact, a file restored elsewhere with
			// the same contents (--clone-from) is cloned, not written; a
			// clone that fails leaves the file as it was, to be written.
			// It takes nothing before its data (cloneOK).
			if src, ok := res.cloneSource(node, location); ok {
				res.changeDir(filepath.Dir(target))
				toClone = append(toClone, &fileToClone{src: src, target: target, location: location,
					node: node, matches: matches, sparse: sparse, fresh: fresh})
				res.trackFile(location, false)
				restoredFileCount++
				if len(toClone) >= cloneBatch {
					return cloneQueued()
				}
				return nil
			}
		}
		// Flags a file system only takes on an empty file (btrfs's
		// no-copy-on-write) go on now, before the file restorer writes
		// its data.
		if flags, ok := res.nodeFileFlags(node, location); ok {
			if err := fs.PrepareFileForFlags(target, flags); err != nil {
				if err := res.sanitizeError(location, err); err != nil {
					return err
				}
			}
		}
		// So do XFS's extent size hints.
		if opts, ok := res.nodeXFSOptions(node, location); ok {
			fs.PrepareFileForXFSOptions(target, opts)
		}
		filerestorer.addFile(location, node.Content, int64(node.Size), matches, sparse, fresh)
		res.trackFile(location, false)
		restoredFileCount++
		return nil
	}

	debug.Log("first pass for %q", dst)

	var buf []byte

	// first tree pass: create directories and collect all files to restore
	err = res.traverseTree(ctx, dst, *res.sn.Tree, treeVisitor{
		enterDir: func(node *data.Node, target, location string) error {
			debug.Log("first pass, enterDir: mkdir %q, leaveDir should restore metadata", location)
			if location != string(filepath.Separator) {
				res.opts.Progress.AddFile(0)
			}
			if node == nil {
				// The target itself: when restoring "ID:subfolder" into
				// a new target, it has the subfolder's node, and gets
				// its casefolding while empty, as any other directory.
				// BackOtter: otherwise it keeps its own metadata, but
				// loses its XFS options until the end once an entry is
				// made in it, as any directory that was there
				// (changeDir), so the entries made in it inherit none
				// of them.
				if targetNode == nil {
					if err := res.ensureDir(target); err != nil {
						return err
					}
					res.noteUntouchedDir(target, nil)
					return nil
				}
				node = targetNode
			} else if err := res.ensureParents(); err != nil {
				return err
			}
			flags, _ := res.nodeFileFlags(node, location)
			return res.ensureDirWithFlags(target, location, node, flags)
		},

		visitNode: func(node *data.Node, target, location string) error {
			debug.Log("first pass, visitNode: mkdir %q, leaveDir on second pass should restore metadata", location)
			if err := res.ensureParents(); err != nil {
				return err
			}
			if err := res.ensureDir(filepath.Dir(target)); err != nil {
				return err
			}

			if node.Type != data.NodeTypeFile {
				if res.linkedInTheWay(node, target) {
					inTheWay = append(inTheWay, secondPassReplacement{node: node, target: target, location: location})
				}
				res.opts.Progress.AddFile(0)
				return nil
			}

			if node.Links > 1 {
				if idx.Has(node.Inode, node.DeviceID) {
					if g := linkGroups[[2]uint64{node.Inode, node.DeviceID}]; g != nil {
						g.others = append(g.others, target)
					}
					if res.linkedInTheWay(node, target) {
						first := idx.Value(node.Inode, node.DeviceID)
						inTheWay = append(inTheWay, secondPassReplacement{node: node, target: target, location: location, first: first})
					}
					// a hardlinked file does not increase the restore size
					res.opts.Progress.AddFile(0)
					return nil
				}
				idx.Add(node.Inode, node.DeviceID, location)
			}

			// BackOtter: under --exact, a file there with other names
			// gets one of its own before the restore writes to it, so
			// that nothing reaches them, unless its names are already
			// exactly the snapshot's (linkGroup).
			shared := res.opts.Exact && !res.opts.DryRun && sharedFile(target)
			sparse := res.nodeSparse(node, location)
			buf, err = res.withOverwriteCheck(ctx, node, target, location, false, buf, func(updateMetadataOnly bool, matches *fileState) error {
				// BackOtter: a file in the way loses the flags that
				// would refuse its being changed (immutable,
				// append-only, undeletable) only as the restore changes
				// it, where its node says what they are: as it is
				// written (writeFile), its link broken
				// (breakLinkForExact), its holes filled (metadataOnly)
				// or its metadata set (restoreNodeMetadataTo).  One
				// whose contents and metadata are right keeps them, and
				// its inode its change time.
				unread := res.warnUnread(node, location)
				if shared && updateMetadataOnly && node.Links > 1 {
					// Its names may be the snapshot's already: that
					// is known once the first pass has seen them all.
					g := &linkGroup{node: node, target: target, location: location, sparse: sparse, unread: unread}
					linkGroups[[2]uint64{node.Inode, node.DeviceID}] = g
					linkGroupOrder = append(linkGroupOrder, g)
					return nil
				}
				if shared {
					removed, err := res.breakLinkForExact(node, target, location)
					if err != nil {
						res.markUnbroken(location)
						return err
					}
					if removed {
						updateMetadataOnly, matches = false, nil
					}
				}
				if updateMetadataOnly {
					// The snapshot's other names for it are linked to
					// it in the second pass: a link to an immutable
					// file is refused.
					if node.Links > 1 && !res.opts.DryRun {
						res.clearRestrictingFlags(node, target)
					}
					res.metadataOnly(node, target, location, sparse)
					res.trackFile(location, true)
					return nil
				}
				return writeFile(node, target, location, matches, sparse, unread)
			})
			return err
		},
	})
	if err != nil {
		return 0, err
	}

	// BackOtter: under --exact, each hard-linked file whose names in the
	// target, all seen now, are exactly the snapshot's keeps its inode;
	// any other gets a name of its own, to be linked to in the second pass.
	for _, g := range linkGroupOrder {
		if !g.kept() {
			removed, err := res.breakLinkForExact(g.node, g.target, g.location)
			if err != nil {
				res.markUnbroken(g.location)
				if err := res.sanitizeError(g.location, err); err != nil {
					return 0, err
				}
				continue
			}
			if removed {
				if err := writeFile(g.node, g.target, g.location, nil, g.sparse, g.unread); err != nil {
					return 0, err
				}
				continue
			}
		}
		res.metadataOnly(g.node, g.target, g.location, g.sparse)
		res.trackFile(g.location, true)
	}

	if !res.opts.DryRun {
		if err := cloneQueued(); err != nil {
			return 0, err
		}
		res.warnNotCloned()
		err = filerestorer.restoreFiles(ctx)
		if err != nil {
			return 0, err
		}
	}

	// BackOtter: what the second pass replaces that has other names goes
	// now, so that --delete knows them in every directory it leaves.
	if err := res.removeReplacedEarly(inTheWay, filerestorer.targetPath); err != nil {
		return 0, err
	}

	debug.Log("second pass for %q", dst)

	// second tree pass: restore special files and filesystem metadata
	err = res.traverseTree(ctx, dst, *res.sn.Tree, treeVisitor{
		visitNode: func(node *data.Node, target, location string) error {
			debug.Log("second pass, visitNode: restore node %q", location)
			if node.Type != data.NodeTypeFile {
				_, err := res.withOverwriteCheck(ctx, node, target, location, false, nil, func(_ bool, _ *fileState) error {
					return res.restoreNodeTo(node, target, location)
				})
				return err
			}

			if idx.Has(node.Inode, node.DeviceID) && idx.Value(node.Inode, node.DeviceID) != location {
				first := idx.Value(node.Inode, node.DeviceID)
				if res.opts.Exact {
					// BackOtter: under --exact, a name of a file left
					// shared isn't linked to it, and a name already of
					// that file stays (a group kept as it is).
					if err := res.unbrokenLink(first); err != nil {
						return err
					}
					if sameFile(filerestorer.targetPath(first), target) {
						return res.restoreNodeMetadataTo(node, target, location)
					}
				}
				_, err := res.withOverwriteCheck(ctx, node, target, location, true, nil, func(_ bool, _ *fileState) error {
					return res.restoreHardlinkAt(node, filerestorer.targetPath(first), target, location)
				})
				return err
			}

			if _, ok := res.hasRestoredFile(location); ok {
				return res.restoreNodeMetadataTo(node, target, location)
			}
			// don't touch skipped files
			return nil
		},
		leaveDir: func(node *data.Node, target, location string, expectedFilenames []string) error {
			// BackOtter: the restore is done with the directory's
			// entries.  One that --delete can't empty still gets its
			// metadata, and its restricting flags (which came off for
			// the removals: changeDir) in the late pass.
			defer delete(res.untouchedDirs, target)
			var delErr error
			if res.opts.Delete {
				delErr = res.removeUnexpectedFiles(ctx, target, location, expectedFilenames)
				if ctx.Err() != nil {
					return delErr
				}
			}

			if node == nil {
				// The target itself: it gets the subfolder's metadata
				// when restoring "ID:subfolder" into a new target, and
				// is left as it is otherwise, as for a whole snapshot,
				// which has no node of its own.
				if targetNode == nil {
					return delErr
				}
				return errors.Join(delErr, res.restoreNodeMetadataTo(targetNode, target, location))
			}

			err := res.restoreNodeMetadataTo(node, target, location)
			if err == nil {
				res.opts.Progress.AddProgress(location, ActionDirRestored, 0, 0)
			}
			return errors.Join(delErr, err)
		},
	})
	if err != nil {
		return restoredFileCount, err
	}
	err = res.restoreFileFlags()
	res.putBackClearedXFS()
	res.warnTotals()
	err = errors.Join(err, res.reportLabelsKept())
	return restoredFileCount, err
}

func (res *Restorer) removeUnexpectedFiles(ctx context.Context, target, location string, expectedFilenames []string) error {
	if !res.opts.Delete {
		panic("internal error")
	}

	entries, err := fs.Readdirnames(fs.NewLocal(), target, fs.O_NOFOLLOW)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}

	keep := map[string]struct{}{}
	for _, name := range expectedFilenames {
		keep[toComparableFilename(name)] = struct{}{}
	}

	for _, entry := range entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		if _, ok := keep[toComparableFilename(entry)]; ok {
			continue
		}

		nodeTarget := filepath.Join(target, entry)
		nodeLocation := filepath.Join(location, entry)

		if target == nodeTarget || !fs.HasPathPrefix(target, nodeTarget) {
			return fmt.Errorf("skipping deletion due to invalid filename: %v", entry)
		}

		// TODO pass a proper value to the isDir parameter once this becomes relevant for the filters
		selectedForRestore, _ := res.SelectFilter(nodeLocation, false)
		// only delete files that were selected for restore
		if selectedForRestore {
			// First collect all files that will be deleted.  BackOtter:
			// and the names of files the restore replaced another name
			// of (removeUnexpected).  An entry that can't be removed is
			// an error of its own, and the others are still removed.
			var filesToDelete, replaced []string
			err := filepath.Walk(nodeTarget, func(path string, fi os.FileInfo, err error) error {
				if err != nil {
					return err
				}
				filesToDelete = append(filesToDelete, path)
				if res.replacedLink(fi) {
					replaced = append(replaced, path)
				}
				return nil
			})
			if err != nil {
				if err := res.sanitizeError(nodeLocation, err); err != nil {
					return err
				}
				continue
			}

			var delErr error
			if !res.opts.DryRun {
				// Perform the deletion.  BackOtter: the directory loses
				// the restricting flags that would refuse that, where
				// its node says what they are (changeDir).  A removal
				// that fails may have removed some of it first: what
				// is gone is reported as deleted.
				res.changeDir(target)
				gone, err := res.removeUnexpected(nodeTarget, nodeLocation, replaced)
				if !gone {
					err = res.sanitizeError(nodeLocation, err)
					filesToDelete = slices.DeleteFunc(filesToDelete, func(path string) bool {
						_, err := fs.Lstat(path)
						return !errors.Is(err, os.ErrNotExist)
					})
				}
				delErr = err
			}

			// Report paths as deleted only after successful removal
			for _, f := range slices.Backward(filesToDelete) {
				res.opts.Progress.ReportDeletion(f)
			}
			if delErr != nil {
				return delErr
			}
		}
	}

	return nil
}

// replacedLink tells whether fi is a name of a file the restore replaced
// another name of (replacedLinks).
func (res *Restorer) replacedLink(fi os.FileInfo) bool {
	if len(res.replacedLinks) == 0 || fi.IsDir() {
		return false
	}
	_, ok := res.replacedLinks[fileID(fi)]
	return ok
}

// secondPassReplacement is a node the second pass of a restore replaces
// what is at target with, a file with other names: a special file, or a
// later name of a hard-linked file, whose first name's location is first.
type secondPassReplacement struct {
	node                    *data.Node
	target, location, first string
}

// linkedInTheWay tells whether what is at target, in the way of node, which
// the second pass replaces (restoreNodeTo, restoreHardlinkAt), is a file
// with other names that a removal would note in replacedLinks
// (clearRestrictingFlagsHeld): only under --delete, which needs them, and
// not under --dry-run, which removes nothing.
func (res *Restorer) linkedInTheWay(node *data.Node, target string) bool {
	if !res.opts.Delete || res.opts.DryRun || !res.nodeFlagsKnown(node) {
		return false
	}
	_, linked := linkedFileID(target)
	return linked
}

// removeReplacedEarly removes, between the passes, what the second pass
// would replace among inTheWay (linkedInTheWay), as it would
// (removeInTheWay), so that the files are in replacedLinks before the
// second pass leaves any directory: --delete removes their unexpected
// names there, in directories before the replaced one too.  The second
// pass then finds nothing in the way.  What can't be removed is left for
// the second pass, which tries again and reports it.  targetPath gives a
// location's target.
func (res *Restorer) removeReplacedEarly(inTheWay []secondPassReplacement, targetPath func(string) string) error {
	for _, r := range inTheWay {
		if !res.secondPassReplaces(r, targetPath) {
			continue
		}
		gone, err := res.removeInTheWay(r.node, r.target, r.location)
		if !gone {
			debug.Log("%v not removed early: %v", r.target, err)
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// secondPassReplaces tells whether the second pass replaces what is at
// r.target, a file with other names, as it decides it there: not a special
// file kept (keptSpecial) or a name of a file kept shared under --exact
// (unbrokenLink, sameFile), nor what --overwrite keeps.
func (res *Restorer) secondPassReplaces(r secondPassReplacement, targetPath func(string) string) bool {
	if r.first != "" {
		if res.opts.Exact && (res.unbrokenLink(r.first) != nil || sameFile(targetPath(r.first), r.target)) {
			return false
		}
	} else if res.keptSpecial(r.node, r.target) {
		return false
	}
	overwrite, err := shouldOverwrite(res.opts.Overwrite, r.node, r.target)
	if err != nil || !overwrite {
		return false
	}
	_, linked := linkedFileID(r.target)
	return linked
}

// removeUnexpected removes path, which --delete removes, and everything
// below it (fs.RemoveAll), as in stock restic: what keeps restricting
// flags of its own stays, and that is the error.  But replaced, the names
// there of files the restore replaced another name of (replacedLink),
// lose those flags first, which were the restore's to manage
// (clearRestrictingFlagsHeld), and are removed one at a time, each held
// open only until it is gone, so that the files' other names, outside the
// target too, get them back.  It tells whether path is gone, as
// removeInTheWay does, and reports for location the flags that can't be
// put back.
func (res *Restorer) removeUnexpected(path, location string, replaced []string) (gone bool, err error) {
	var perr error
	for _, name := range replaced {
		putBack := clearFlagsHeld(name)
		// One that stays makes RemoveAll fail, below.
		if err := fs.Remove(name); err != nil {
			debug.Log("%v not removed: %v", name, err)
		}
		perr = errors.Join(perr, putBack())
	}
	err = fs.RemoveAll(path)
	if perr != nil {
		perr = fmt.Errorf("restricting flags not put back on its other names: %w", perr)
	}
	if err != nil {
		if perr != nil {
			err = errors.Join(err, perr)
		}
		return false, err
	}
	if perr != nil {
		return true, res.sanitizeError(location, perr)
	}
	return true, nil
}

func (res *Restorer) trackFile(location string, metadataOnly bool) {
	res.fileList[location] = metadataOnly
}

func (res *Restorer) hasRestoredFile(location string) (metadataOnly bool, ok bool) {
	metadataOnly, ok = res.fileList[location]
	return metadataOnly, ok
}

func (res *Restorer) withOverwriteCheck(ctx context.Context, node *data.Node, target, location string, isHardlink bool, buf []byte, cb func(updateMetadataOnly bool, matches *fileState) error) ([]byte, error) {
	overwrite, err := shouldOverwrite(res.opts.Overwrite, node, target)
	if err != nil {
		return buf, err
	} else if !overwrite {
		size := node.Size
		if isHardlink {
			size = 0
		}
		res.opts.Progress.AddSkippedFile(location, size)
		return buf, nil
	}

	var matches *fileState
	updateMetadataOnly := false
	if node.Type == data.NodeTypeFile && !isHardlink {
		// if a file fails to verify, then matches is nil which results in restoring from scratch
		matches, buf, _ = res.verifyFile(ctx, target, node, false, res.opts.Overwrite == OverwriteIfChanged, buf)
		// skip files that are already correct completely
		updateMetadataOnly = !matches.NeedsRestore()
	}

	return buf, cb(updateMetadataOnly, matches)
}

func shouldOverwrite(overwrite OverwriteBehavior, node *data.Node, destination string) (bool, error) {
	if overwrite == OverwriteAlways || overwrite == OverwriteIfChanged {
		return true, nil
	}

	fi, err := fs.Lstat(destination)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		return false, err
	}

	switch overwrite {
	case OverwriteIfNewer:
		// return if node is newer
		return node.ModTime.After(fi.ModTime()), nil
	case OverwriteNever:
		// file exists
		return false, nil
	}
	panic("unknown overwrite behavior")
}

// Snapshot returns the snapshot this restorer is configured to use.
func (res *Restorer) Snapshot() *data.Snapshot {
	return res.sn
}

// Number of workers in VerifyFiles.
const nVerifyWorkers = 8

// VerifyFiles checks whether all regular files in the snapshot res.sn
// have been successfully written to dst. It stops when it encounters an
// error. It returns that error and the number of files it has successfully
// verified.
func (res *Restorer) VerifyFiles(ctx context.Context, dst string, countRestoredFiles uint64, p restic.Counter) (int, error) {
	type mustCheck struct {
		node *data.Node
		path string
	}

	var (
		nchecked uint64
		work     = make(chan mustCheck, 2*nVerifyWorkers)
	)

	p.SetMax(countRestoredFiles)
	defer p.Done()

	g, ctx := errgroup.WithContext(ctx)

	// Traverse tree and send jobs to work.
	g.Go(func() error {
		defer close(work)

		err := res.traverseTree(ctx, dst, *res.sn.Tree, treeVisitor{
			visitNode: func(node *data.Node, target, location string) error {
				if node.Type != data.NodeTypeFile {
					return nil
				}
				if metadataOnly, ok := res.hasRestoredFile(location); !ok || metadataOnly {
					return nil
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case work <- mustCheck{node, target}:
					return nil
				}
			},
		})
		return err
	})

	for range nVerifyWorkers {
		g.Go(func() (err error) {
			var buf []byte
			for job := range work {
				_, buf, err = res.verifyFile(ctx, job.path, job.node, true, false, buf)
				err = res.sanitizeError(job.path, err)
				if err != nil || ctx.Err() != nil {
					break
				}
				p.Add(1)
				atomic.AddUint64(&nchecked, 1)
			}
			return err
		})
	}

	return int(nchecked), g.Wait()
}

type fileState struct {
	blobMatches []bool
	sizeMatches bool
}

func (s *fileState) NeedsRestore() bool {
	if s == nil {
		return true
	}
	if !s.sizeMatches {
		return true
	}
	for _, match := range s.blobMatches {
		if !match {
			return true
		}
	}
	return false
}

func (s *fileState) HasMatchingBlob(i int) bool {
	if s == nil || s.blobMatches == nil {
		return false
	}
	return i < len(s.blobMatches) && s.blobMatches[i]
}

// Verify that the file target has the contents of node.
//
// buf and the first return value are scratch space, passed around for reuse.
// Reusing buffers prevents the verifier goroutines allocating all of RAM and
// flushing the filesystem cache (at least on Linux).
func (res *Restorer) verifyFile(ctx context.Context, target string, node *data.Node, failFast bool, trustMtime bool, buf []byte) (*fileState, []byte, error) {
	f, err := fs.OpenFile(target, fs.O_RDONLY|fs.O_NOFOLLOW, 0)
	if err != nil {
		return nil, buf, err
	}
	// BackOtter: reading the file leaves its atime, restored or not, alone.
	fs.SetNoatime(f)
	defer func() {
		_ = f.Close()
	}()

	fi, err := f.Stat()
	sizeMatches := true
	switch {
	case err != nil:
		return nil, buf, err
	case !fi.Mode().IsRegular():
		return nil, buf, errors.Errorf("Expected %s to be a regular file", target)
	case int64(node.Size) != fi.Size():
		if failFast {
			return nil, buf, errors.Errorf("Invalid file size for %s: expected %d, got %d",
				target, node.Size, fi.Size())
		}
		sizeMatches = false
	}

	if trustMtime && fi.ModTime().Equal(node.ModTime) && sizeMatches {
		return &fileState{nil, sizeMatches}, buf, nil
	}

	matches := make([]bool, len(node.Content))
	var offset int64
	for i, blobID := range node.Content {
		if ctx.Err() != nil {
			return nil, buf, ctx.Err()
		}
		length, found := res.repo.LookupBlobSize(restic.BlobHandle{Type: restic.DataBlob, ID: blobID})
		if !found {
			return nil, buf, errors.Errorf("Unable to fetch blob %s", blobID)
		}

		if length > uint(cap(buf)) {
			buf = make([]byte, 2*length)
		}
		buf = buf[:length]

		_, err = f.ReadAt(buf, offset)
		if err == io.EOF && !failFast {
			sizeMatches = false
			break
		}
		if err != nil {
			return nil, buf, err
		}
		matches[i] = blobID.Equal(restic.Hash(buf))
		if failFast && !matches[i] {
			return nil, buf, errors.Errorf(
				"Unexpected content in %s, starting at offset %d",
				target, offset)
		}
		offset += int64(length)
	}

	state := &fileState{matches, sizeMatches}
	if state.NeedsRestore() && fs.ExtendedStat(fi).Links > 1 {
		// createFile replaces files with multiple hard links by an empty file,
		// so none of the existing blobs can be reused
		state.blobMatches = make([]bool, len(node.Content))
	}

	return state, buf, nil
}
