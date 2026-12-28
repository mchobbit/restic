package restorer

// BackOtter: restore --exact and --clone-from, as in rustic-bko
// (rustic_core's commands/restore/exact.rs).
//
// --exact makes a target that is there already (a btrfs snapshot of a tree
// restored before, bko-holt's shared snapshots) exactly the snapshot,
// writing only what differs, so that what is the same stays shared: no
// write reaches an entry that already matches, and none reaches the other
// names of a hard-linked file.  --clone-from gives it files whose contents
// were restored elsewhere on the same file system, cloned whole instead of
// written; each clone is compared with the file's blobs before it takes the
// file's place.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/debug"
	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/fs"
	"github.com/restic/restic/internal/restic"

	"golang.org/x/sync/errgroup"
)

// selinuxLabel is the extended attribute that holds a file's SELinux label.
const selinuxLabel = "security.selinux"

// CloneSources are files restored elsewhere, by their contents (the blobs a
// snapshot lists for them), which a restore with --exact may clone instead
// of writing (Restorer.CloneSources).
type CloneSources struct {
	byContent map[string]string
}

// contentKey is the key content has in CloneSources.
func contentKey(content restic.IDs) string {
	var b strings.Builder
	b.Grow(len(content) * len(restic.ID{}))
	for _, id := range content {
		_, _ = b.Write(id[:])
	}
	return b.String()
}

// add notes that path holds content.  The first file given for some
// contents is the one cloned.
func (c *CloneSources) add(content restic.IDs, path string) {
	if c.byContent == nil {
		c.byContent = make(map[string]string)
	}
	key := contentKey(content)
	if _, ok := c.byContent[key]; !ok {
		c.byContent[key] = path
	}
}

// Get returns a file that holds content, if there is one.
func (c *CloneSources) Get(content restic.IDs) (string, bool) {
	if c == nil || len(content) == 0 {
		return "", false
	}
	path, ok := c.byContent[contentKey(content)]
	return path, ok
}

// Len returns the number of contents there are files for.
func (c *CloneSources) Len() int {
	if c == nil {
		return 0
	}
	return len(c.byContent)
}

// NewCloneSources returns the regular files of the snapshot's tree tree (a
// directory's), restored at dir, by their contents: those of their size that
// are there now, but none at or below dest, the restore's target, when that
// is inside dir.  dir should hold the tree as restored, unchanged since: a
// file with other contents is found out only once it is cloned.  The
// target doesn't (a snapper snapshot inside the subvolume cloned from,
// seeded from it until restored): a file there would be cloned onto
// itself, or give another file its seeded contents.  The tree is walked
// depth first, in the order of its names.  As in rustic-bko
// (Repository::clone_sources).
func NewCloneSources(ctx context.Context, repo restic.BlobLoader, tree restic.ID, dir, dest string) (*CloneSources, error) {
	c := &CloneSources{}
	skip, inside := pathBelow(dir, dest)
	if inside && skip == "" {
		return c, nil // the target is dir itself
	}
	var walk func(id restic.ID, rel string) error
	walk = func(id restic.ID, rel string) error {
		tree, err := data.LoadTree(ctx, repo, id)
		if err != nil {
			return err
		}
		for item := range tree {
			if item.Error != nil {
				return item.Error
			}
			node := item.Node
			if node.Name != filepath.Base(filepath.Join(string(filepath.Separator), node.Name)) {
				continue // an invalid name, which the restore refuses too
			}
			nodeRel := filepath.Join(rel, node.Name)
			if inside && fs.HasPathPrefix(skip, nodeRel) {
				continue
			}
			switch {
			case node.Type == data.NodeTypeDir && node.Subtree != nil:
				if err := walk(*node.Subtree, nodeRel); err != nil {
					return err
				}
			case node.Type == data.NodeTypeFile && node.Size > 0 && len(node.Content) > 0:
				// Only files that are there, of their size: not what dir
				// doesn't hold (the paths below other subvolumes' mount
				// points, aliases).
				path := filepath.Join(dir, nodeRel)
				if fi, err := fs.Lstat(path); err == nil && fi.Mode().IsRegular() && uint64(fi.Size()) == node.Size {
					c.add(node.Content, path)
				}
			}
		}
		return nil
	}
	return c, walk(tree, "")
}

// pathBelow returns path's path below dir ("" for dir itself), and whether it
// is there, as both resolve (symbolic links, "..", relative paths) where they
// can, or else as they are written.
func pathBelow(dir, path string) (string, bool) {
	resolve := func(p string) (string, error) {
		p, err := filepath.Abs(p)
		if err != nil {
			return "", err
		}
		return filepath.EvalSymlinks(p)
	}
	if d, err := resolve(dir); err == nil {
		if p, err := resolve(path); err == nil {
			if rel, ok := relBelow(d, p); ok {
				return rel, true
			}
		}
	}
	return relBelow(filepath.Clean(dir), filepath.Clean(path))
}

// relBelow is pathBelow for clean paths, as they are.
func relBelow(dir, path string) (string, bool) {
	if !fs.HasPathPrefix(dir, path) {
		return "", false
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return "", false
	}
	if rel == "." {
		rel = ""
	}
	return rel, true
}

// breakHardLink, removeSELinuxLabel and clearFlagsHeld are
// fs.BreakHardLink, fs.RemoveSELinuxLabel and fs.ClearRestrictingFlagsHeld,
// replaced by tests.
var (
	breakHardLink      = fs.BreakHardLink
	removeSELinuxLabel = fs.RemoveSELinuxLabel
	clearFlagsHeld     = fs.ClearRestrictingFlagsHeld
)

// sharedFile tells whether target is a regular file with other names, which
// under --exact gets a name of its own before the restore writes to it
// (breakLinkForExact), unless its names are already exactly the snapshot's
// (linkGroup).
func sharedFile(target string) bool {
	fi, err := fs.Lstat(target)
	return err == nil && fi.Mode().IsRegular() && fs.ExtendedStat(fi).Links > 1
}

// breakLinkForExact gives the existing regular file at target, which has
// other names, a name of its own (fs.BreakHardLink), so that no write or
// metadata change of the restore reaches them; the second pass makes the
// hard links the snapshot has.  Its restricting flags come off first, where
// the node says what they are, for the rename or removal, and go back on
// the file it was after, which its other names still are, through a
// descriptor held open (clearRestrictingFlagsHeld): they keep them, and
// target, a new file now, gets its node's in the late pass.  That they
// can't be put back is an error for location, reported (sanitizeError).
// It tells whether target is gone (removed where the file system can't
// clone), to be written whole.  After an error target is still shared, with
// the restricting flags it had: the restore leaves it alone (markUnbroken).
func (res *Restorer) breakLinkForExact(node *data.Node, target, location string) (removed bool, err error) {
	res.changeDir(filepath.Dir(target))
	putBack := res.clearRestrictingFlagsHeld(node, target)
	cloned, err := breakHardLink(target)
	perr := putBack(err == nil)
	if err != nil {
		if perr != nil {
			err = errors.Join(err, fmt.Errorf("its restricting flags not set back: %w", perr))
		}
		return false, fmt.Errorf("left as it is, its hard link not broken: %w", err)
	}
	debug.Log("hard link of %v broken, cloned: %v", target, cloned)
	if perr != nil {
		if err := res.sanitizeError(location, fmt.Errorf("restricting flags not put back on its other names: %w", perr)); err != nil {
			return !cloned, err
		}
	}
	return !cloned, nil
}

// markUnbroken notes that the file at location, whose hard link
// breakLinkForExact couldn't break, is left as it is: no contents, no
// holes filled, no metadata, nor any of the snapshot's other names for it
// linked to it (unbrokenLink), so that nothing of the restore reaches the
// names it shares the file with.
func (res *Restorer) markUnbroken(location string) {
	if res.unbroken == nil {
		res.unbroken = make(map[string]struct{})
	}
	res.unbroken[location] = struct{}{}
}

// unbrokenLink returns the error for the name at location of a hard-linked
// file whose first name, first, is left as it is (markUnbroken), and so
// isn't linked to: nil when first isn't.
func (res *Restorer) unbrokenLink(first string) error {
	if _, ok := res.unbroken[first]; !ok {
		return nil
	}
	return fmt.Errorf("not linked to %v, left as it is: its hard link not broken", first)
}

// linkGroup is, under --exact, a hard-linked file of the snapshot whose
// first name in the target is a file with other names and the snapshot's
// contents: it is left alone when its names in the target are already
// exactly the snapshot's (kept), and otherwise gets a name of its own, once
// the first pass has seen them all (RestoreTo).
type linkGroup struct {
	node             *data.Node
	target, location string
	sparse, unread   bool
	// others are the targets of the snapshot's other names for it.
	others []string
}

// kept tells whether the names the target has for g's file are exactly the
// snapshot's, as one file: the file at g's first name has a link for each
// of them and no more (none outside the target, or the restore), and every
// other name is that file.  Then nothing of the restore can reach a name
// the snapshot hasn't got, and the group keeps its inode.
func (g *linkGroup) kept() bool {
	fi, err := fs.Lstat(g.target)
	if err != nil || !fi.Mode().IsRegular() || fs.ExtendedStat(fi).Links != uint64(1+len(g.others)) {
		return false
	}
	for _, other := range g.others {
		ofi, err := fs.Lstat(other)
		if err != nil || !os.SameFile(fi, ofi) {
			return false
		}
	}
	return true
}

// cloneOK tells whether node's contents may come from a clone: not when its
// file takes flags or options before its data (btrfs's no-copy-on-write,
// which a clone refuses; XFS's extent size hint).
func (res *Restorer) cloneOK(node *data.Node, location string) bool {
	if flags, ok := res.nodeFileFlags(node, location); ok && fs.HasFlagsBeforeData(flags) {
		return false
	}
	_, hasXfsOpts := res.nodeXFSOptions(node, location)
	return !hasXfsOpts
}

// cloneSource returns the file restored elsewhere (CloneSources) that the
// contents of the file node, which the restore would write, are cloned from,
// if there is one.
func (res *Restorer) cloneSource(node *data.Node, location string) (string, bool) {
	if !res.opts.Exact {
		return "", false
	}
	src, ok := res.CloneSources.Get(node.Content)
	return src, ok && res.cloneOK(node, location)
}

// fileToClone is a file the restore clones from one restored elsewhere, src
// (cloneFiles), or else writes: with fileRestorer.addFile's arguments.
type fileToClone struct {
	src, target, location string
	node                  *data.Node
	matches               *fileState
	sparse, fresh         bool
	// err is why it wasn't cloned, and differs whether the clone was made,
	// but hadn't node's contents (or couldn't be read).
	err     error
	differs bool
}

// cloneBatch is how many files RestoreTo queues for cloneFiles, whose nodes
// it holds until then; replaced by tests.
var cloneBatch = 10_000

// cloneFiles clones files, as many at once as VerifyFiles reads, as each
// clone is read and compared with its node's blobs (verifyFile) before it
// takes the file's place: what is at src may be another file of that size
// (one below a mount point at the backup), or have changed.  It returns
// those that weren't cloned, which are as they were (fs.CloneFile), for the
// restore to write.  One that left its temporary file in the target is a
// warning naming it; those that hadn't the contents are counted, for
// warnNotCloned.
func (res *Restorer) cloneFiles(ctx context.Context, files []*fileToClone) (failed []*fileToClone, err error) {
	work := make(chan *fileToClone)
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		defer close(work)
		for _, f := range files {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case work <- f:
			}
		}
		return nil
	})
	for range nVerifyWorkers {
		g.Go(func() error {
			var buf []byte
			for f := range work {
				f.err = fs.CloneFile(f.src, f.target, int64(f.node.Size), func(clone string) (err error) {
					_, buf, err = res.verifyFile(ctx, clone, f.node, true, false, buf)
					f.differs = err != nil
					return err
				})
				if f.err == nil {
					action := ActionFileUpdated
					if f.matches == nil {
						action = ActionFileRestored
					}
					res.opts.Progress.AddProgress(f.location, action, f.node.Size, f.node.Size)
				}
			}
			return ctx.Err()
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	for _, f := range files {
		if f.err == nil {
			res.clonedFiles++
			res.clonedBytes += f.node.Size
			continue
		}
		debug.Log("%v not cloned from %v: %v", f.target, f.src, f.err)
		var left *fs.TempFileLeftError
		if errors.As(f.err, &left) {
			res.warn(fmt.Sprintf("%v: not cloned from %v, and its clone's %v", f.location, f.src, left))
		}
		if f.differs {
			if res.notCloned == 0 {
				res.firstNotCloned = f.location
			}
			res.notCloned++
		}
		failed = append(failed, f)
	}
	return failed, nil
}

// warnNotCloned says, once for the whole restore, how many files weren't
// cloned as their source hadn't their contents, or couldn't be read.
func (res *Restorer) warnNotCloned() {
	if res.notCloned == 0 {
		return
	}
	files := "1 file,"
	if res.notCloned > 1 {
		files = fmt.Sprintf("%d files, the first", res.notCloned)
	}
	res.warn(fmt.Sprintf("--clone-from: written from the backup, not cloned, as the file there has other contents or can't be read: %v %v", files, res.firstNotCloned))
}

// Cloned returns the number of files the restore cloned (--clone-from) and
// their size.
func (res *Restorer) Cloned() (files uint64, bytes uint64) {
	return res.clonedFiles, res.clonedBytes
}

// keptSpecial tells whether target, under --exact, already is the special
// file node (a symbolic link to the same target, a FIFO, the same device),
// which then stays as it is, and so stays shared.
func (res *Restorer) keptSpecial(node *data.Node, target string) bool {
	if !res.opts.Exact {
		return false
	}
	fi, err := fs.Lstat(target)
	if err != nil {
		return false
	}
	mode := fi.Mode()
	switch node.Type {
	case data.NodeTypeSymlink:
		if mode&os.ModeSymlink == 0 {
			return false
		}
		link, err := os.Readlink(target)
		return err == nil && link == node.LinkTarget
	case data.NodeTypeFifo:
		return mode&os.ModeNamedPipe != 0
	case data.NodeTypeDev:
		return mode&os.ModeDevice != 0 && mode&os.ModeCharDevice == 0 && fs.ExtendedStat(fi).Device == node.Device
	case data.NodeTypeCharDev:
		return mode&os.ModeCharDevice != 0 && fs.ExtendedStat(fi).Device == node.Device
	}
	return false
}

// sameFile tells whether a and b are the same file.
func sameFile(a, b string) bool {
	afi, err := fs.Lstat(a)
	if err != nil {
		return false
	}
	bfi, err := fs.Lstat(b)
	return err == nil && os.SameFile(afi, bfi)
}

// metadataMatches tells whether what is at target already has node's
// metadata, under --exact, which then leaves it untouched: setting it again
// would change its inode (the change time), which a btrfs snapshot then no
// longer shares.  It matches when what a backup would record for it now
// (nodeNow) is node, but for what a restore doesn't set (sameMetadata).
// With --ownership-by-name as root it never matches: the IDs node's names
// have here may differ from its own.  Anything that can't be read doesn't
// match, but for an ACL that the user may not read (nodeNow).
func (res *Restorer) metadataMatches(node *data.Node, target string) bool {
	owner := os.Geteuid() == 0
	if owner && res.opts.OwnershipByName {
		return false
	}
	now, ok := nodeNow(target)
	return ok && res.sameAsNode(now, node, owner)
}

// sameAsNode tells whether now, what nodeNow returned for a file, has node's
// metadata (sameMetadata, with owner).  In a snapshot whose nodes may lack
// illumos ACLs that their files had (an older BackOtter's), one that node
// lacks and now has is no difference (fs.WithoutACLsLeftOut); it goes from now.
func (res *Restorer) sameAsNode(now, node *data.Node, owner bool) bool {
	if res.sn.MayLackACLs() {
		for name, value := range now.GenericAttributes {
			if value = fs.WithoutACLsLeftOut(name, value, node.GenericAttributes[name]); value == nil {
				delete(now.GenericAttributes, name)
			} else {
				now.GenericAttributes[name] = value
			}
		}
	}
	return sameMetadata(now, node, owner, res.sn.FromBackOtter(), res.XattrSelectFilter)
}

// nodeNow returns what a backup with real access times would record for
// what is at target now, if it can all be read, but for an ACL that the user
// may not read (fs.WithoutRefusedACLs): that is taken for none.
func nodeNow(target string) (*data.Node, bool) {
	f, err := fs.NewLocal().OpenFile(target, fs.O_NOFOLLOW, true)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	complete := true
	node, err := f.ToNode(false, func(string, ...any) { complete = false })
	err = fs.WithoutRefusedACLs(err)
	if err != nil || node == nil || !complete {
		debug.Log("metadata of %v not read whole: %v", target, err)
		return nil, false
	}
	return node, true
}

// sameMetadata tells whether now, what a backup would record for a file,
// has node's metadata, as a restore sets it: its type, mode, times (the
// mtime in place of a missing atime; none when node has no mtime), owner's
// IDs when owner, size (a regular file's), symlink target or device, those
// extended attributes selected for the restore, and generic attributes, as
// sameGenericAttributes compares them for a snapshot from BackOtter or not
// (fromBackOtter).  Not what a restore doesn't set: the change time, the
// inode, the device, the link count, the owner's names, the contents
// (verified apart).
func sameMetadata(now, node *data.Node, owner, fromBackOtter bool, xattrSelected func(string) bool) bool {
	if now.Type != node.Type || now.Mode != node.Mode {
		return false
	}
	if owner && (now.UID != node.UID || now.GID != node.GID) {
		return false
	}
	if !node.ModTime.IsZero() {
		atime := node.AccessTime
		if atime.IsZero() {
			atime = node.ModTime
		}
		if !now.ModTime.Equal(node.ModTime) || !now.AccessTime.Equal(atime) {
			return false
		}
	}
	switch node.Type {
	case data.NodeTypeFile:
		if now.Size != node.Size {
			return false
		}
	case data.NodeTypeSymlink:
		if now.LinkTarget != node.LinkTarget {
			return false
		}
	case data.NodeTypeDev, data.NodeTypeCharDev:
		if now.Device != node.Device {
			return false
		}
	}
	return sameXattrs(now.ExtendedAttributes, node.ExtendedAttributes, xattrSelected) &&
		sameGenericAttributes(now, node, fromBackOtter)
}

// sameXattrs tells whether a and b hold the same extended attributes of
// those selected, in any order.
func sameXattrs(a, b []data.ExtendedAttribute, selected func(string) bool) bool {
	pick := func(attrs []data.ExtendedAttribute) []data.ExtendedAttribute {
		picked := make([]data.ExtendedAttribute, 0, len(attrs))
		for _, attr := range attrs {
			if selected(attr.Name) {
				picked = append(picked, attr)
			}
		}
		slices.SortFunc(picked, func(x, y data.ExtendedAttribute) int { return strings.Compare(x.Name, y.Name) })
		return picked
	}
	return slices.EqualFunc(pick(a), pick(b), func(x, y data.ExtendedAttribute) bool {
		return x.Name == y.Name && bytes.Equal(x.Value, y.Value)
	})
}

// sameGenericAttributes tells whether now, what a backup would record for a
// file, holds node's generic attributes as a restore leaves them, with the
// same values, however their JSON is spaced.  Not those a restore doesn't
// set: unix.sparse (the holes, which go with the contents: metadataOnly
// fills them), the birth time, compared as a restore can set it
// (fs.SameBirthTime: on FreeBSD and NetBSD a backup records one for every
// file, which a node from elsewhere hasn't got), nor, unless the snapshot is
// from BackOtter (fromBackOtter), one that node hasn't got: that is
// unknown, and the restore leaves what the file has.
func sameGenericAttributes(now, node *data.Node, fromBackOtter bool) bool {
	for name := range node.GenericAttributes {
		if _, ok := now.GenericAttributes[name]; !ok && !skippedGenericAttribute(name) {
			return false
		}
	}
	for name, vnow := range now.GenericAttributes {
		if skippedGenericAttribute(name) {
			continue
		}
		vnode, ok := node.GenericAttributes[name]
		if !ok {
			if fromBackOtter {
				return false
			}
			continue
		}
		if !sameJSON(vnow, vnode) {
			return false
		}
	}
	return fs.SameBirthTime(now, node)
}

// skippedGenericAttribute tells whether sameGenericAttributes leaves the
// generic attribute name out, or compares it apart: unix.sparse and
// unix.birthtime.
func skippedGenericAttribute(name data.GenericAttributeType) bool {
	return name == data.TypeUnixSparse || name == data.TypeUnixBirthTime
}

// sameJSON tells whether a and b are the same JSON, however spaced.
func sameJSON(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	var ca, cb bytes.Buffer
	return json.Compact(&ca, a) == nil && json.Compact(&cb, b) == nil && bytes.Equal(ca.Bytes(), cb.Bytes())
}

// removeLabel removes, under --exact, the SELinux label of target where its
// node has none and the label is selected for the restore: a btrfs snapshot
// made exact inherits its base's labels, and the snapshot restored may have
// none (Tumbleweed's snapper snapshots).  Elsewhere a label stays, as
// before.  A file system without extended attributes, or a file without a
// label, is nothing to do; any other failure is an error (S10).  Wherever
// SELinux is active, enforcing or permissive, the kernel refuses to remove
// a label (EACCES), root too, and would for every file of such a snapshot:
// those refusals are one error for the whole restore (labelsKept,
// reportLabelsKept), naming the first file and how many there were; any
// other failure is the file's.
func (res *Restorer) removeLabel(node *data.Node, target, location string) error {
	if !res.opts.Exact || !res.XattrSelectFilter(selinuxLabel) {
		return nil
	}
	for _, attr := range node.ExtendedAttributes {
		if attr.Name == selinuxLabel {
			return nil
		}
	}
	err := removeSELinuxLabel(target)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, syscall.EACCES):
		if res.labelsKept.count == 0 {
			res.labelsKept.first, res.labelsKept.err = location, err
		}
		res.labelsKept.count++
		return nil
	}
	return fmt.Errorf("SELinux label the snapshot hasn't got not removed: %w", err)
}

// labelsKept are the SELinux labels removeLabel was refused to remove: how
// many, and the first file's location and error.
type labelsKept struct {
	count int
	first string
	err   error
}

// reportLabelsKept reports the SELinux labels removeLabel was refused to
// remove, if any, as one error, at the first file's location.
func (res *Restorer) reportLabelsKept() error {
	kept := res.labelsKept
	res.labelsKept = labelsKept{}
	if kept.count == 0 {
		return nil
	}
	return res.sanitizeError(kept.first, fmt.Errorf("SELinux labels the snapshot hasn't got not removed: %d files in all, the first: %w", kept.count, kept.err))
}
