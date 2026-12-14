package fs

import (
	"encoding/binary"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/errors"
	rtest "github.com/restic/restic/internal/test"
)

func TestRestoreSymlinkTimestampsError(t *testing.T) {
	d := t.TempDir()
	// BackOtter: with an mtime; a node without one sets no times.
	node := data.Node{Type: data.NodeTypeSymlink, ModTime: time.Unix(1, 0)}
	err := nodeRestoreTimestamps(&node, d+"/nosuchfile")
	rtest.Assert(t, errors.Is(err, fs.ErrNotExist), "want ErrNotExist, got %q", err)
	rtest.Assert(t, strings.Contains(err.Error(), d), "filename not in %q", err)
}

// TestNodeRestoreMetadataNotRoot restores, not as root, a node owned by root
// with a trusted.* extended attribute: lchown's EPERM is ignored, but the
// trusted.* attribute's is a warning naming it, which doesn't keep the
// user.* attribute from being set.
func TestNodeRestoreMetadataNotRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root")
	}
	path := filepath.Join(t.TempDir(), "file")
	rtest.OK(t, os.WriteFile(path, nil, 0o600))
	now := time.Now()
	node := &data.Node{
		Type: data.NodeTypeFile, Mode: 0o644, UID: 0, GID: 0, ModTime: now, AccessTime: now,
		ExtendedAttributes: []data.ExtendedAttribute{
			{Name: "trusted.bko", Value: []byte("t")},
			{Name: "user.bko", Value: []byte("u")},
		},
	}
	err := NodeRestoreMetadata(node, path, func(msg string) { t.Errorf("warning: %v", msg) },
		func(string) bool { return true }, false)
	rest, warnings := SplitWarnings(err)
	rtest.OK(t, rest)
	rtest.Equals(t, 1, len(warnings))
	var notRoot *NotRootWarning
	rtest.Assert(t, errors.As(warnings[0], &notRoot), "not a NotRootWarning: %v", warnings[0])
	rtest.Equals(t, path, notRoot.Path)
	rtest.Equals(t, 1, len(notRoot.Errs))
	rtest.Assert(t, strings.Contains(notRoot.Error(), "trusted.bko"), "trusted.bko not named in %q", notRoot)
	rtest.Assert(t, !strings.Contains(notRoot.Error(), "user.bko"), "user.bko named in %q", notRoot)

	if value, err := getxattr(path, "user.bko"); err == nil && value != nil {
		rtest.Equals(t, []byte("u"), value)
	}
}

// TestNodeRestoreExtendedAttributesUnsupported restores extended attributes
// that the file system doesn't support (Linux knows no "bogus." namespace:
// EOPNOTSUPP) beside one it does: one warning names them all, and the
// others are set.
func TestNodeRestoreExtendedAttributesUnsupported(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	rtest.OK(t, os.WriteFile(file, []byte("x"), 0o600))
	if err := setxattr(file, "user.probe", []byte("x")); err != nil {
		t.Skipf("no user extended attributes here: %v", err)
	}
	node := &data.Node{Type: data.NodeTypeFile, ExtendedAttributes: []data.ExtendedAttribute{
		{Name: "bogus.one", Value: []byte("1")},
		{Name: "user.kept", Value: []byte("2")},
		{Name: "bogus.two", Value: []byte("3")},
	}}
	err := nodeRestoreExtendedAttributes(node, file, func(string) bool { return true })
	var w *XattrsWarning
	rtest.Assert(t, errors.As(err, &w), "no XattrsWarning: %v", err)
	rtest.Equals(t, []string{"bogus.one", "bogus.two"}, w.Names)
	rtest.Assert(t, IsWarning(err), "%v is not a warning", err)
	rest, warnings := SplitWarnings(err)
	rtest.Assert(t, rest == nil && len(warnings) == 1, "split into %v and %v", rest, warnings)
	rtest.Equals(t, file+": extended attributes bogus.one, bogus.two not set, not supported by the target file system: operation not supported", err.Error())
	value, err := getxattr(file, "user.kept")
	rtest.OK(t, err)
	rtest.Equals(t, "2", string(value))
}

func TestXattrKept(t *testing.T) {
	for name, kept := range map[string]bool{
		"user.backotter":                 true,
		"trusted.backotter":              true,
		"bcachefs.compression":           true,
		"bcachefs.project":               false,
		"bcachefs.projectx":              true,
		"bcachefs_effective.project":     false,
		"bcachefs_effective.compression": false,
	} {
		rtest.Equals(t, kept, xattrKept(name))
	}
}

// TestNodeRestoreMetadataACLUnsupported restores a 0600 file with a named
// user's ACL entry (the mode shows the ACL's mask in its group bits: 0660)
// onto a file system that refuses POSIX ACLs (ramfs, ZFS with acltype=off,
// noacl mounts: EOPNOTSUPP).  The owning group, which had no access, must
// get none.
func TestNodeRestoreMetadataACLUnsupported(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	rtest.OK(t, os.WriteFile(src, nil, 0o600))
	rtest.OK(t, os.WriteFile(dst, nil, 0o600))

	// u::rw-, u:UID:rw-, g::---, m::rw-, o::--- as posix_acl_xattr.
	acl := binary.LittleEndian.AppendUint32(nil, 2) // the version
	for _, e := range []struct {
		tag, perm uint16
		id        uint32
	}{
		{0x01, 6, math.MaxUint32},      // ACL_USER_OBJ
		{0x02, 6, uint32(os.Getuid())}, // ACL_USER
		{0x04, 0, math.MaxUint32},      // ACL_GROUP_OBJ
		{0x10, 6, math.MaxUint32},      // ACL_MASK
		{0x20, 0, math.MaxUint32},      // ACL_OTHER
	} {
		acl = binary.LittleEndian.AppendUint16(acl, e.tag)
		acl = binary.LittleEndian.AppendUint16(acl, e.perm)
		acl = binary.LittleEndian.AppendUint32(acl, e.id)
	}
	if err := setxattr(src, "system.posix_acl_access", acl); err != nil {
		t.Skipf("no POSIX ACLs here: %v", err)
	}
	meta, err := NewLocal().OpenFile(src, O_NOFOLLOW, true)
	rtest.OK(t, err)
	node, err := meta.ToNode(false, t.Logf)
	rtest.OK(t, err)
	rtest.OK(t, meta.Close())
	rtest.Equals(t, os.FileMode(0o660), node.Mode.Perm())

	// The target has no POSIX ACLs.
	defer func(orig func(path, name string, data []byte) error) { setxattrFunc = orig }(setxattrFunc)
	setxattrFunc = func(path, name string, value []byte) error {
		if strings.HasPrefix(name, "system.posix_acl_") {
			return &os.PathError{Op: "setxattr " + name, Path: path, Err: syscall.EOPNOTSUPP}
		}
		return setxattr(path, name, value)
	}
	err = NodeRestoreMetadata(node, dst, func(msg string) { t.Log(msg) },
		func(string) bool { return true }, false)
	rest, warnings := SplitWarnings(err)
	rtest.OK(t, rest)

	fi, err := os.Stat(dst)
	rtest.OK(t, err)
	rtest.Assert(t, fi.Mode().Perm()&0o070 == 0,
		"owning group (group::--- in the source) got access: mode %#o, warnings %v", fi.Mode().Perm(), warnings)
}
