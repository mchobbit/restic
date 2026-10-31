//go:build !windows

package fs

import (
	"fmt"
	"os"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/errors"
)

func lchown(name string, node *data.Node, lookupByName bool, warn func(msg string)) error {
	uid := node.UID
	gid := node.GID
	if lookupByName {
		// Fall back to the numeric ids stored in the snapshot if a name is
		// missing or cannot be resolved on this host.
		if node.User != "" {
			if id, ok := lookupUid(node.User); ok {
				uid = id
			} else if warn != nil {
				warn(fmt.Sprintf("cannot resolve user %q for %v, using uid %d", node.User, name, uid))
			}
		}
		if node.Group != "" {
			if id, ok := lookupGid(node.Group); ok {
				gid = id
			} else if warn != nil {
				warn(fmt.Sprintf("cannot resolve group %q for %v, using gid %d", node.Group, name, gid))
			}
		}
	}

	return os.Lchown(name, int(uid), int(gid))
}

// nodeRestoreGenericAttributes restores the OS's own attributes that go
// before the mode (FreeBSD's system extended attributes, Linux's project
// ID, illumos' SID owners, extended attributes' metadata and ZFS project).  The other generic attributes kept on Unix systems are restored
// later: ACLs after the mode (nodeRestoreACLs), ZFS DOS flags and file
// flags after everything else, by the restorer calling RestoreZFSDosFlags
// and RestoreFileFlags; unix.birthtime with the timestamps
// (nodeRestoreBirthTime).  unix.sparse only tells the restorer how to write a
// file's contents.
func nodeRestoreGenericAttributes(node *data.Node, path string, warn func(msg string)) error {
	return errors.Join(nodeRestoreOSAttributes(node, path),
		data.HandleAllUnknownGenericAttributesFound(node.GenericAttributes, warn))
}

// nodeFillGenericAttributes records the file's flags, on the systems that
// keep them, its ACLs and other attributes on FreeBSD and illumos, its birth
// time where the stat has one (FreeBSD, NetBSD; illumos' is read with the
// system attributes), and whether it has holes.
func nodeFillGenericAttributes(node *data.Node, path string, fi *ExtendedFileInfo) error {
	node.SetBirthTime(fi.BirthTime)
	nodeFillSparse(node, path, fi)
	return errors.Join(nodeFillFileFlags(node, path, fi), nodeFillOSAttributes(node, path, fi))
}
