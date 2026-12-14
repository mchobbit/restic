//go:build freebsd || netbsd

package fs

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"unsafe"

	"github.com/restic/restic/internal/data"
	rtest "github.com/restic/restic/internal/test"
)

// The kernel copies exactly sizeof(struct acl) bytes in and out.
func TestRawACLSize(t *testing.T) {
	rtest.Equals(t, uintptr(8+4*4+aclMaxEntries*16), unsafe.Sizeof(rawACL{}))
}

// A restore takes away what the node hasn't got and the file got since the
// backup: a directory's default ACL, a named user's entry in an access ACL
// (chmod only rewrites the mask), and, beside the system extended attributes
// the node has, any other.  Needs POSIX.1e ACLs (UFS mounted "acls", FFSv2ea
// with "posix1eacls"); the system extended attributes need root.
func TestRestoreRemovesACLsNotInNode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "share")
	rtest.OK(t, os.Mkdir(dir, 0o755))
	secret := filepath.Join(dir, "secret")
	rtest.OK(t, os.WriteFile(secret, []byte("secret"), 0o640))
	if v, err := lpathconf(dir, osACLs.pcACLExtended); err != nil || v != 1 {
		t.Skipf("no POSIX.1e ACLs here: %v %v", v, err)
	}
	root := os.Geteuid() == 0
	if root {
		rtest.OK(t, setSystemExtattr(secret, "bko.kept", []byte("kept")))
	}
	nodeOf := func(path string) *data.Node {
		meta, err := NewLocal().OpenFile(path, O_NOFOLLOW, true)
		rtest.OK(t, err)
		node, err := meta.ToNode(false, t.Logf)
		rtest.OK(t, err)
		rtest.OK(t, meta.Close())
		return node
	}
	dirNode, secretNode := nodeOf(dir), nodeOf(secret)

	// Since the backup: www (80) gets into both.
	named := []aclEntry{
		{Tag: aclUserObj, ID: aclUndefinedID, Perm: 7},
		{Tag: aclUser, ID: 80, Perm: 7},
		{Tag: aclGroupObj, ID: aclUndefinedID, Perm: 5},
		{Tag: aclMask, ID: aclUndefinedID, Perm: 7},
		{Tag: aclOther, ID: aclUndefinedID, Perm: 0},
	}
	rtest.OK(t, setACL(dir, aclTypeDefault, named))
	rtest.OK(t, setACL(secret, aclTypeAccess, named))
	if root {
		rtest.OK(t, setSystemExtattr(secret, "bko.extra", []byte("extra")))
	}

	all := func(string) bool { return true }
	for path, node := range map[string]*data.Node{dir: dirNode, secret: secretNode} {
		rtest.OK(t, NodeRestoreMetadata(node, path, func(msg string) { t.Log(msg) }, all, false))
	}

	acl, err := getACL(dir, aclTypeDefault)
	rtest.OK(t, err)
	if len(acl) != 0 {
		t.Errorf("default ACL the node hasn't got left on the directory: %v", acl)
	}
	acl, err = getACL(secret, aclTypeAccess)
	rtest.OK(t, err)
	if slices.ContainsFunc(acl, func(e aclEntry) bool { return e.Tag == aclUser }) {
		t.Errorf("named user's entry the node hasn't got left on the file: %v", acl)
	}
	if root {
		names, err := listSystemExtattrs(secret)
		rtest.OK(t, err)
		if slices.Contains(names, "bko.extra") {
			t.Errorf("system extended attribute the node hasn't got left on the file: %v", names)
		}
	}
}
