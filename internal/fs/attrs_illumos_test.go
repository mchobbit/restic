//go:build illumos

package fs

import (
	"errors"
	"fmt"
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
		rtest.Assert(t, !ClearACLs(node, path), "an ACL that root may not read")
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

// Only a refusal to read an ACL is reported.  Any other error is logged, such
// as errno -1, which an NFSv3 mount of a ZFS file system gives for every file.
func TestClearACLRefused(t *testing.T) {
	for errno, want := range map[unix.Errno]bool{unix.EACCES: true, unix.EPERM: true,
		unix.Errno(0xffffffff): false, unix.EIO: false, unix.ENOSYS: false} {
		a := aclCall{"acl", "f", func(cmd int, _ int, _ *rawACE) (int, error) {
			if cmd == aceGetACLCnt {
				return 3, nil
			}
			return -1, errno
		}}
		rtest.Assert(t, clearACL(a, 0o644, false) == want, "%v: refused: %v", errno, !want)
	}
}

// An ACL that the user may not read is a warning only if it stays: chmod(2)
// takes it off under aclmode=discard.  Needs root, and ZFS as TestClearACLs.
func TestUnreadACLs(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("not running as root")
	}
	dir := t.TempDir()
	rtest.OK(t, os.Chmod(filepath.Dir(dir), 0o755)) // MkdirTemp's is 0700
	path := filepath.Join(dir, "file")
	rtest.OK(t, os.WriteFile(path, nil, 0o600))
	const user = 60001 // nobody
	denied := append([]aceEntry{{Who: user, Mask: aceReadACL, Type: aceAccessDenied}}, aceTrivialACL(0o644, false)...)
	if err := setACE(path, denied); err != nil {
		t.Skipf("can't set an ACL (not ZFS?): %v", err)
	}
	node := &data.Node{Type: data.NodeTypeFile, Mode: 0o644}
	asUser := func(f func()) {
		rtest.OK(t, unix.Seteuid(user))
		defer func() { rtest.OK(t, unix.Seteuid(0)) }()
		f()
	}

	asUser(func() {
		rtest.Assert(t, ClearACLs(node, path), "the refusal isn't told")
		var w *NotRootWarning
		err := UnreadACLs(node, path)
		rtest.Assert(t, errors.As(err, &w), "expected a *NotRootWarning, got %v", err)
	})
	// As chmod(2) leaves it.
	rtest.OK(t, setACE(path, aceTrivialACL(0o644, false)))
	asUser(func() { rtest.OK(t, UnreadACLs(node, path)) })
}

// An ACL that denies the user read_acl, a file's or an extended attribute's,
// is an error of its file, but for "restore --exact" (WithoutRefusedACLs),
// which gets a node without that ACL.  Needs root, and ZFS as TestClearACLs.
func TestFillRefusedACL(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("not running as root")
	}
	dir := t.TempDir()
	rtest.OK(t, os.Chmod(filepath.Dir(dir), 0o755)) // MkdirTemp's is 0700
	const user = 60001                              // nobody
	denied := append([]aceEntry{{Who: user, Mask: aceReadACL, Type: aceAccessDenied}}, aceTrivialACL(0o644, false)...)

	for _, attr := range []bool{false, true} {
		path := filepath.Join(dir, fmt.Sprintf("file-%v", attr))
		rtest.OK(t, os.WriteFile(path, nil, 0o644))
		a := pathACL(path)
		if attr {
			rtest.OK(t, setxattr(path, "note", []byte("v")))
			f, err := openAttr(path, "note", unix.O_RDONLY)
			rtest.OK(t, err)
			defer func() { _ = f.Close() }()
			a = fdACL(int(f.Fd()), f.Name())
		}
		if err := a.set(denied); err != nil {
			t.Skipf("can't set an ACL (not ZFS?): %v", err)
		}

		hasACL := func(node *data.Node) bool {
			_, ok := node.GenericAttributes[data.TypeIllumosACL]
			var metas map[string]xattrMeta
			_, err := node.GenericAttribute(data.TypeIllumosXattrMeta, &metas)
			rtest.OK(t, err)
			rtest.Equals(t, attr, len(metas) == 1)
			return ok || len(metas["note"].ACL) > 0
		}
		fill := func() (*data.Node, error) {
			node := &data.Node{Type: data.NodeTypeFile, Mode: 0o644}
			fi, err := os.Lstat(path)
			rtest.OK(t, err)
			return node, nodeFillOSAttributes(node, path, ExtendedStat(fi))
		}
		node, err := fill()
		rtest.OK(t, err)
		rtest.Assert(t, hasACL(node), "attribute %v: root's backup has no ACL", attr)

		rtest.OK(t, unix.Seteuid(user))
		node, err = fill()
		rtest.OK(t, unix.Seteuid(0))
		rtest.Assert(t, errors.Is(err, unix.EACCES), "attribute %v: expected EACCES, got %v", attr, err)
		rtest.OK(t, WithoutRefusedACLs(err))
		rtest.Assert(t, !hasACL(node), "attribute %v: an ACL that the user may not read", attr)
	}
}
