//go:build freebsd

package fs

import (
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/debug"
	"golang.org/x/sys/unix"
)

const fileFlagsAttribute = data.TypeFreeBSDFileFlags

// restrictingFlags are the flags ClearRestrictingFlags clears here (bsd_flags.go).
const restrictingFlags = freebsdRestrictingFlags

// From FreeBSD's <sys/stat.h>.
const (
	ufSettable = 0x0000ffff // the flags an owner may set
	sfSettable = 0xffff0000 // the flags only root may set
	sfSnapshot = 0x00200000 // a UFS snapshot file
)

// freebsdFileFlags are the flags kept: all that an owner or root can set,
// which leaves out SF_SNAPSHOT.
const freebsdFileFlags = (ufSettable | sfSettable) &^ sfSnapshot

func nodeFillFileFlags(node *data.Node, path string, fi *ExtendedFileInfo) error {
	s, ok := fi.sys.(*syscall.Stat_t)
	if !ok {
		return nil
	}
	flags := s.Flags & freebsdFileFlags
	if !keptFreeBSDFileFlags(flags, isZFS(path, node.Type, s.Dev)) {
		return nil
	}
	// 0 too on ZFS: archive cleared (SetFileFlags would leave it out).
	_ = node.SetGenericAttribute(fileFlagsAttribute, flags)
	return nil
}

// zfsDevices caches, by device (st_dev), whether a file system is ZFS, for
// the backup to ask once per file system.
var zfsDevices sync.Map

// isZFS tells whether the file at path, of type typ, on device dev, is on
// ZFS, by the same rule as rustic-bko (on_zfs in its osattrs/freebsd.rs):
// where statfs(2) says so, or, whatever it calls the mount (nullfs, as a
// jail's), where the file has the holes of ZFS before OpenZFS 2.4
// (holesAsOldZFS) or answers the project ioctl ZFS has from then on
// (answersAsZFS).
//
// Only an answer is remembered for the device.  ENOTTY is one, "not ZFS",
// NFS's for a ZFS dataset too.  Where there is none (OpenZFS 2.4 or later
// under another name, and the file can't be opened), this file is taken not
// to be on ZFS, and the next one of that file system is asked again.
//
// statfs(2) follows symlinks, so for a symlink it asks about the directory
// the symlink is in, which is on the same file system.
func isZFS(path string, typ data.NodeType, dev uint64) bool {
	if zfs, ok := zfsDevices.Load(dev); ok {
		return zfs.(bool)
	}
	on := path
	if typ == data.NodeTypeSymlink {
		on = filepath.Dir(path)
	}
	var st unix.Statfs_t
	if err := unix.Statfs(on, &st); err != nil {
		debug.Log("statfs %v on device %#x: %v", on, dev, err)
		return false
	}
	zfs, known := unix.ByteSliceToString(st.Fstypename[:]) == "zfs" || holesAsOldZFS(path), true
	if !zfs {
		if typ != data.NodeTypeFile && typ != data.NodeTypeDir {
			// Not opened itself (a symlink, a device, a FIFO): its directory.
			path, typ = filepath.Dir(path), data.NodeTypeDir
		}
		zfs, known = answersAsZFS(path, typ, dev)
	}
	if known {
		zfsDevices.Store(dev, zfs)
	}
	return zfs
}

// holesAsOldZFS tells whether the file at path (a symlink itself) is on a ZFS
// before OpenZFS 2.4 (FreeBSD 13 and 14, MidnightBSD 4), by the smallest hole
// lpathconf(2) gives it: always 512 bytes there, through nullfs too, and in a
// jail.  UFS gives its block size, 4096 or more, tmpfs a page, NFS 0 or its
// I/O size, msdosfs and cd9660 EINVAL.
func holesAsOldZFS(path string) bool {
	const pcMinHoleSize = 21 // _PC_MIN_HOLE_SIZE, <sys/unistd.h>
	size, err := lpathconf(path, pcMinHoleSize)
	return err == nil && size == 512
}

// answersAsZFS tells whether the regular file or directory at path, of type
// typ, answers ZFS's project ioctl, which only ZFS has, from OpenZFS 2.4 on:
// another file system says ENOTTY.  known is false when that can't be told:
// it can't be opened, isn't on device dev, or the ioctl fails some other way.
func answersAsZFS(path string, typ data.NodeType, dev uint64) (zfs, known bool) {
	fd, err := openForFlags(path, typ, nil)
	if err != nil {
		debug.Log("open %v to tell its file system: %v", path, err)
		return false, false
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Dev != dev {
		return false, false
	}
	err = ioctlZfsxattr(fd, zfsIOCFSGetXattr, &zfsxattr{})
	return err == nil, err == nil || err == unix.ENOTTY
}

func restoreFileFlags(path string, _ data.NodeType, flags uint32, _ []byte) error {
	// Leave the flags that aren't kept as the file has them.
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return &os.PathError{Op: "lstat", Path: path, Err: err}
	}
	own := st.Flags &^ freebsdFileFlags
	return changeBitsBestEffort(fileFlagsAttribute, "file flags", st.Flags&freebsdFileFlags, flags&freebsdFileFlags, func(f uint32) error {
		return lchflags(path, own|f)
	})
}
