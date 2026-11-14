package fs

import (
	"time"

	"github.com/restic/restic/internal/data"
)

// Birth times (unix.birthtime) are kept on FreeBSD, NetBSD and illumos.
// illumos sets one like any other system attribute (birthtime_illumos.go).
// FreeBSD and NetBSD have no call that sets a birth time, but their kernels
// lower it to any mtime set earlier than it, on UFS2, FFSv2 and ZFS alike,
// for files, directories and symlinks, and for their owners too.  So a
// birth time earlier than the mtime is set as the mtime first, leaving the
// atime as it is, and the final atime and mtime then leave it
// (birthtime_bsd.go).  One that is not earlier needs nothing: the final
// times lower the new file's birth time, the time of the restore, to the
// mtime, the closest they can get.

// birthTimeFirst returns the mtime to set before node's final atime and
// mtime on FreeBSD and NetBSD, for its birth time to come back, and whether
// there is one to set: its birth time, when that is earlier than its mtime.
//
//nolint:unused // used on FreeBSD and NetBSD
func birthTimeFirst(node *data.Node) (time.Time, bool, error) {
	birth, ok, err := node.BirthTime()
	if !ok || err != nil || !birth.Before(node.ModTime) {
		return time.Time{}, false, err
	}
	return birth, true, nil
}

// SameBirthTime tells whether now, what a backup would record for a file,
// has the birth time a restore of node would leave it with: any, where
// either has none (a system or file system that keeps none, a node from
// one), since a restore then sets none.  On FreeBSD and NetBSD, which can
// only lower a birth time, and lower it to node's mtime as well, a file
// whose birth time is node's or earlier, and no later than node's mtime,
// keeps it: a restore would leave it as it is.  Elsewhere (illumos) it is
// node's.  A birth time that can't be decoded is none.
func SameBirthTime(now, node *data.Node) bool {
	have, ok, err := now.BirthTime()
	if !ok || err != nil {
		return true
	}
	want, ok, err := node.BirthTime()
	if !ok || err != nil {
		return true
	}
	if !birthTimeLowered {
		return have.Equal(want)
	}
	if !node.ModTime.IsZero() && node.ModTime.Before(want) {
		want = node.ModTime
	}
	return !have.After(want)
}
