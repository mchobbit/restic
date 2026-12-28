package fs

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/debug"
	"github.com/restic/restic/internal/errors"
)

// illumos ACLs, as ZFS keeps them: NFSv4-style ACEs (ace_t in <sys/acl.h>),
// the ACL a file's mode gives it, which a backup leaves out, and the rule
// illumos uses to call an ACL trivial.  Plain Go, so that it is tested on any
// OS; the library calls are in attrs_illumos.go.

const (
	// a_type
	aceAccessAllowed = 0x0000
	aceAccessDenied  = 0x0001

	// a_flags
	aceFileInherit       = 0x0001
	aceDirectoryInherit  = 0x0002
	aceNoPropagate       = 0x0004
	aceInheritOnly       = 0x0008
	aceIdentifierGroup   = 0x0040
	aceOwner             = 0x1000
	aceGroup             = 0x2000
	aceEveryone          = 0x4000
	aceTypeFlags         = aceOwner | aceGroup | aceEveryone | aceIdentifierGroup
	aceInheritanceFlags  = aceFileInherit | aceDirectoryInherit | aceNoPropagate | aceInheritOnly
	aceReadData          = 0x00000001
	aceWriteData         = 0x00000002
	aceAppendData        = 0x00000004
	aceReadNamedAttrs    = 0x00000008
	aceWriteNamedAttrs   = 0x00000010
	aceExecute           = 0x00000020
	aceDeleteChild       = 0x00000040
	aceReadAttributes    = 0x00000080
	aceWriteAttributes   = 0x00000100
	aceDelete            = 0x00010000
	aceReadACL           = 0x00020000
	aceWriteACL          = 0x00040000
	aceWriteOwner        = 0x00080000
	aceSynchronize       = 0x00100000
	aceOwnerOnlyAllowed  = aceWriteOwner | aceWriteACL | aceWriteAttributes | aceWriteNamedAttrs
	aceNeverDeniedByMode = aceReadACL | aceReadAttributes
)

// aceEntry is one ACE of an illumos ACL (ace_t), as restic keeps it: ids are
// numeric, as the file's owner and group are, but an ACE for a SID (an
// ephemeral id, aceNamesSID) has the SID too, which a restore maps to the id
// it has there.  Readers that don't know "sid" ignore it.
type aceEntry struct {
	Who   uint32 `json:"who"`
	Mask  uint32 `json:"mask"`
	Flags uint16 `json:"flags,omitempty"`
	Type  uint16 `json:"type,omitempty"`
	SID   string `json:"sid,omitempty"`
}

const (
	// illumosMaxUID is MAXUID: the uids and gids above it are ephemeral,
	// those idmap(8) hands out for SIDs (Windows users and groups, as the
	// SMB server and ZFS keep them), and only for as long as it runs: after
	// a reboot the same SID can get another one.
	illumosMaxUID = 2147483647
	// illumosNobody is UID_NOBODY and GID_NOBODY, what an id idmap can't
	// map becomes.
	illumosNobody = 60001
)

// aceNamesSID tells whether e is for a user or group (ACE_IDENTIFIER_GROUP)
// that is a SID: not owner@, group@ or everyone@, and an ephemeral id.
func aceNamesSID(e aceEntry) bool {
	return e.Flags&(aceOwner|aceGroup|aceEveryone) == 0 && e.Who > illumosMaxUID
}

// splitSID splits a SID, such as S-1-5-21-1111-2222-3333-1001, at its last
// dash into what idmap calls its prefix and its RID.
func splitSID(sid string) (string, uint32, error) {
	i := strings.LastIndexByte(sid, '-')
	if i <= 0 || !strings.HasPrefix(sid, "S-") {
		return "", 0, fmt.Errorf("malformed SID %q", sid)
	}
	rid, err := strconv.ParseUint(sid[i+1:], 10, 32)
	if err != nil {
		return "", 0, fmt.Errorf("malformed SID %q", sid)
	}
	return sid[:i], uint32(rid), nil
}

// aceIsTrivial is ace_trivial_common() from illumos' acl_common.c, by which
// ls(1) leaves the "+" off, but for its check of the owner's own rights:
// whether an ACL has entries for owner@, group@ and everyone@ alone, and none
// of a kind no mode gives.  It can still say more than the mode does (a group
// allowed append_data and not write_data), so a backup doesn't go by it alone
// (aceLeftOut).  An older BackOtter's did, and left such an ACL out
// (WithoutACLsLeftOut).
func aceIsTrivial(acl []aceEntry) bool {
	for _, e := range acl {
		switch e.Flags & aceTypeFlags {
		case aceOwner, aceGroup | aceIdentifierGroup, aceEveryone:
		default:
			return false // a named user or group
		}
		if e.Flags&aceInheritanceFlags != 0 {
			return false
		}
		// Nobody is denied reading basic attributes or the ACL by a mode.
		if e.Mask&aceNeverDeniedByMode != 0 && e.Type == aceAccessDenied {
			return false
		}
		// A mode never grants delete, nor delete_child without write.
		if e.Mask&aceDelete != 0 {
			return false
		}
		if e.Mask&aceDeleteChild != 0 && e.Mask&aceWriteData == 0 {
			return false
		}
		// Only owner@ is allowed to change the ACL, owner and attributes.
		if e.Type == aceAccessAllowed && e.Flags&aceOwner == 0 && e.Mask&aceOwnerOnlyAllowed != 0 {
			return false
		}
	}
	return true
}

// aceNoACLs tells errors reading an ACL that mean the file system has no such
// ACLs, rather than that reading it failed.  A refusal (EACCES where the ACL
// denies the user read_acl, EPERM) is not among them: such an ACL is there,
// and whoever can't read it says so.
func aceNoACLs(err error) bool {
	return errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EINVAL)
}

// aceReadError returns err, from reading an ACL, as the error of its file:
// none if it means that there is no ACL (aceNoACLs), and a refusal as a
// refusedACLError, as fillACLs does on FreeBSD and NetBSD.
func aceReadError(err error) error {
	if aceNoACLs(err) {
		debug.Log("no ACL: %v", err)
		return nil
	}
	if errors.Is(err, os.ErrPermission) {
		return &refusedACLError{err}
	}
	return err
}

// aceTrivialACL is acl_trivial_create() from illumos' acl_common.c: the
// trivial ACL of a file (a directory, if dir) with the permission bits mode,
// which says what the mode says and no more.  It's what ZFS gives a new file:
// owner@, group@ and everyone@ allowed what their bits say, before them owner@
// allowed and then owner@ and group@ denied what a later class has and they
// don't.
func aceTrivialACL(mode uint32, dir bool) []aceEntry {
	write := uint32(aceWriteData | aceAppendData)
	if dir {
		write |= aceDeleteChild
	}
	// The bits of one class (the owner's are shifted by 6, the group's by 3)
	// as a mask.
	class := func(shift int) (mask uint32) {
		if mode>>shift&4 != 0 {
			mask |= aceReadData
		}
		if mode>>shift&2 != 0 {
			mask |= write
		}
		if mode>>shift&1 != 0 {
			mask |= aceExecute
		}
		return mask
	}
	owner, group, everyone := class(6), class(3), class(0)

	var acl []aceEntry
	add := func(mask uint32, flags, typ uint16) {
		acl = append(acl, aceEntry{Who: math.MaxUint32, Mask: mask, Flags: flags, Type: typ})
	}
	if allow := owner &^ group & everyone; allow != 0 {
		add(allow, aceOwner, aceAccessAllowed)
	}
	if deny := (group | everyone) &^ owner; deny != 0 {
		add(deny, aceOwner, aceAccessDenied)
	}
	if deny := everyone &^ group; deny != 0 {
		add(deny, aceGroup|aceIdentifierGroup, aceAccessDenied)
	}
	const basic = aceReadACL | aceReadAttributes | aceReadNamedAttrs | aceSynchronize
	add(owner|basic|aceOwnerOnlyAllowed, aceOwner, aceAccessAllowed)
	add(group|basic, aceGroup|aceIdentifierGroup, aceAccessAllowed)
	add(everyone|basic, aceEveryone, aceAccessAllowed)
	return acl
}

// aceGivenByMode tells whether acl is the one the permission bits mode give a
// file (a directory, if dir), aceTrivialACL's, entry for entry.  A file can
// have a directory's too, as ZFS 2.2 on Linux gives it: delete_child says
// nothing of a file.  (An ACL that says the mode's rights in other entries, as
// OpenSolaris gave every file, counts as another here, and is kept: that costs
// a little space, never metadata.)
func aceGivenByMode(acl []aceEntry, mode uint32, dir bool) bool {
	is := func(dir bool) bool {
		return slices.EqualFunc(acl, aceTrivialACL(mode, dir), func(a, b aceEntry) bool {
			// owner@, group@ and everyone@ carry no id; don't let a file
			// system's choice of filler for it matter.
			a.Who = b.Who
			return a == b
		})
	}
	return is(dir) || !dir && is(true)
}

// aceMode returns the permission bits that the trivial ACL acl (aceIsTrivial)
// gives a file, as illumos' zfs_mode_compute() makes them: the first entry that
// names a right decides it, for owner@ or group@, or for everyone@, who is all
// three classes.
func aceMode(acl []aceEntry) uint32 {
	var mode, seen uint32
	for _, e := range acl {
		classes := uint32(0o010)
		switch e.Flags & aceTypeFlags {
		case aceOwner:
			classes = 0o100
		case aceEveryone:
			classes = 0o111
		}
		for _, right := range []struct{ mask, bit uint32 }{{aceReadData, 4}, {aceWriteData, 2}, {aceExecute, 1}} {
			if e.Mask&right.mask != 0 {
				bits := classes * right.bit &^ seen
				seen |= bits
				if e.Type == aceAccessAllowed {
					mode |= bits
				}
			}
		}
	}
	return mode
}

// aceLeftOut tells whether a backup leaves out acl, that of a file (a
// directory, if dir) with the permission bits mode, so that the restored file
// gets the one its mode gives.
//
// On illumos that is the ACL it had: whatever ZFS's aclmode and aclinherit are,
// a new file has it, and one whose mode was set, unless entries were added or
// its directory handed some down.  Any other gives the file its mode there, so
// the two always agree.
//
// Not so in a dataset received from Linux: with acltype=posix ZFS builds a new
// file's ACL there from the mode asked for, and then takes the umask off the
// mode alone, so that a file of mode 0644 has 0666's ACL.  A restore, which
// sets the ACL after the mode, would open the file to everyone.  So a trivial
// ACL of another mode is left out, too, as an older BackOtter's backup left out
// every trivial one.
func aceLeftOut(acl []aceEntry, mode uint32, dir bool) bool {
	return aceGivenByMode(acl, mode, dir) || aceIsTrivial(acl) && aceMode(acl) != mode&0o777
}

// aceRecorded returns acl, that of a file (a directory, if dir) or an extended
// attribute with the permission bits mode, as a backup records it: nil if it
// leaves it out (aceLeftOut), else with the SIDs of its entries, which nameSIDs
// finds.
func aceRecorded(acl []aceEntry, mode uint32, dir bool, nameSIDs func([]aceEntry)) []aceEntry {
	if aceLeftOut(acl, mode, dir) {
		return nil
	}
	nameSIDs(acl)
	return acl
}

// nodeRecordACL records acl, that of node's file, as its illumos.acl, unless a
// backup leaves it out (aceRecorded).
func nodeRecordACL(node *data.Node, acl []aceEntry, nameSIDs func([]aceEntry)) error {
	acl = aceRecorded(acl, uint32(node.Mode.Perm()), node.Type == data.NodeTypeDir, nameSIDs)
	if len(acl) == 0 {
		return nil
	}
	return node.SetGenericAttribute(data.TypeIllumosACL, acl)
}

// aceBeforeChmod returns the ACL a restore gives a file (a directory, if dir)
// that has acl, and had none in the snapshot, before chmod(2) gives it the
// permission bits mode.  It is nil if acl is one that a mode gives, this or
// another: that one chmod(2) replaces whole, whatever ZFS's aclmode is.
//
// Any other can't be left to it.  Under passthrough and groupmask it keeps the
// entries that name a user or group, or are inheritable.  Under restricted it
// fails for a file with those, and for one whose owner@ is denied a right of
// aceOwnerOnlyAllowed or isn't given it, which aceIsTrivial doesn't look at.
//
// It is the ACL mode gives, with the owner's read and write (a directory's
// search, too) added until then: the restore may still need them.
func aceBeforeChmod(acl []aceEntry, mode uint32, dir bool) []aceEntry {
	// One that a mode gives is that of the mode it says, no other.
	if len(acl) == 0 || aceGivenByMode(acl, aceMode(acl), dir) {
		return nil
	}
	if dir {
		return aceTrivialACL(mode|0o700, true)
	}
	return aceTrivialACL(mode|0o600, false)
}

// WithoutACLsLeftOut returns now, the value of the generic attribute name a
// backup would record for a file, without the illumos ACLs that want, its
// node's value (nil if it has none), lacks and an older BackOtter left out of
// a snapshot though they aren't the mode's (aceIsTrivial); nil when nothing is
// left.  The file may have had such an ACL at backup, so restore --exact
// doesn't count it as a difference: setting the file's metadata would take it
// off (chmod(2)).
func WithoutACLsLeftOut(name data.GenericAttributeType, now, want json.RawMessage) json.RawMessage {
	switch {
	case name == data.TypeIllumosACL && want == nil:
		var acl []aceEntry
		if json.Unmarshal(now, &acl) == nil && aceIsTrivial(acl) {
			return nil
		}
	case name == data.TypeIllumosXattrMeta && want != nil:
		var metas, wanted map[string]xattrMeta
		if json.Unmarshal(now, &metas) != nil || json.Unmarshal(want, &wanted) != nil {
			return now
		}
		leftOut := false
		for attr, meta := range metas {
			w, ok := wanted[attr]
			if ok && len(meta.ACL) > 0 && len(w.ACL) == 0 && aceIsTrivial(meta.ACL) {
				meta.ACL = nil
				metas[attr] = meta
				leftOut = true
			}
		}
		if !leftOut {
			return now
		}
		if buf, err := json.Marshal(metas); err == nil {
			return buf
		}
	}
	return now
}
