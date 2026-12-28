//go:build freebsd || netbsd

package fs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"github.com/restic/restic/internal/data"
	rtest "github.com/restic/restic/internal/test"
	"golang.org/x/sys/unix"
)

// The kernel copies exactly sizeof(struct acl) bytes in and out.
func TestRawACLSize(t *testing.T) {
	rtest.Equals(t, uintptr(8+4*4+aclMaxEntries*16), unsafe.Sizeof(rawACL{}))
}

// An NFSv4 ACL that denies the user read_acl is an error of its file; the
// user's lack of the system extended attributes is none.  Needs root, and a
// file system with NFSv4 ACLs (ZFS on FreeBSD, UFS mounted nfsv4acls, NetBSD's
// FFSv2ea mounted nfs4acls).
func TestFillRefusedACL(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("not running as root")
	}
	dir := t.TempDir()
	rtest.OK(t, os.Chmod(filepath.Dir(dir), 0o755)) // MkdirTemp's is 0700
	path := filepath.Join(dir, "file")
	rtest.OK(t, os.WriteFile(path, nil, 0o644))
	const user = 60001
	denied := append([]aclEntry{{Tag: aclUser, ID: user, Perm: aclReadACL, Type: aclEntryTypeDeny}}, nfs4TrivialACL(0o644)...)
	if err := setACL(path, aclTypeNFS4, denied); err != nil {
		t.Skipf("can't set an NFSv4 ACL: %v", err)
	}

	fill := func() (*data.Node, error) {
		node := &data.Node{Type: data.NodeTypeFile, Mode: 0o644}
		fi, err := os.Lstat(path)
		rtest.OK(t, err)
		return node, nodeFillOSAttributes(node, path, ExtendedStat(fi))
	}
	node, err := fill()
	rtest.OK(t, err)
	var acl []aclEntry
	ok, err := node.GenericAttribute(osACLs.aclNFS4, &acl)
	rtest.OK(t, err)
	rtest.Assert(t, ok, "root's backup has no ACL")

	rtest.OK(t, unix.Seteuid(user))
	defer func() { rtest.OK(t, unix.Seteuid(0)) }()
	_, err = fill()
	rtest.Assert(t, errors.Is(err, unix.EACCES), "expected EACCES, got %v", err)
}
