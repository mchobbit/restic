//go:build illumos

package fs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/restic/restic/internal/data"
	rtest "github.com/restic/restic/internal/test"
	"golang.org/x/sys/unix"
)

func TestSIDNamerReportsOnce(t *testing.T) {
	sidsLost.Store(false)
	defer sidsLost.Store(false)

	rtest.Assert(t, (&sidNamer{}).report("/a") == nil, "report without a failure")

	// idmapd offline: a warning, not an error, and once per backup.
	s := &sidNamer{err: idmapStat(-9993)}
	err := s.report("/b")
	var w *BackupWarning
	rtest.Assert(t, errors.As(err, &w), "expected a *BackupWarning, got %v", err)
	rtest.Equals(t, "idmap offline: SID owners not kept: idmap status -9993", err.Error())
	rtest.Assert(t, s.report("/c") == nil, "second report")
	rtest.Assert(t, (&sidNamer{err: idmapStat(-9993)}).report("/d") == nil, "report for another file")
}

// QA 33: a file whose node has no ACL, in a snapshot that has every one, loses
// its own before chmod(2), and so does an extended attribute: here one that
// denies owner@ write_acl, for which chmod(2) fails under aclmode=restricted.
// Needs ZFS (TMPDIR on a ZFS file system; /tmp is tmpfs).
func TestClearACLs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	rtest.OK(t, os.WriteFile(path, nil, 0o600))
	odd := append([]aceEntry{{Who: 0xffffffff, Mask: aceWriteACL, Flags: aceOwner, Type: aceAccessDenied}},
		aceTrivialACL(0o644, false)...)
	if err := setACE(path, odd); err != nil {
		t.Skipf("can't set an ACL (not ZFS?): %v", err)
	}
	all := []aclCall{pathACL(path)}
	for _, name := range []string{"acl", "plain"} {
		rtest.OK(t, setxattr(path, name, []byte(name)))
		f, err := openAttr(path, name, unix.O_RDONLY)
		rtest.OK(t, err)
		defer func() { _ = f.Close() }()
		all = append(all, fdACL(int(f.Fd()), f.Name()))
	}
	node := &data.Node{Type: data.NodeTypeFile, Mode: 0o640,
		ExtendedAttributes: []data.ExtendedAttribute{{Name: "acl"}, {Name: "plain"}}}
	rtest.OK(t, node.SetGenericAttribute(data.TypeIllumosXattrMeta,
		map[string]xattrMeta{"acl": {Mode: 0o444, ACL: odd}, "plain": {Mode: 0o444}}))
	cleared := func() (acls [][]aceEntry) {
		for _, a := range all {
			rtest.OK(t, a.set(odd))
		}
		rtest.OK(t, ClearACLs(node, path))
		for _, a := range all {
			acl, err := a.get()
			rtest.OK(t, err)
			acls = append(acls, acl)
		}
		return acls
	}
	// The attribute's owner can still write its value.
	rtest.Equals(t, [][]aceEntry{aceTrivialACL(0o640, false), odd, aceTrivialACL(0o644, false)}, cleared())

	// A node with one: nodeRestoreACLs replaces the file's.
	rtest.OK(t, node.SetGenericAttribute(data.TypeIllumosACL, odd))
	rtest.Equals(t, odd, cleared()[0])
}
