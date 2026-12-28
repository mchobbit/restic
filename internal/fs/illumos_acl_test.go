package fs

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"syscall"
	"testing"

	"github.com/restic/restic/internal/data"
	rtest "github.com/restic/restic/internal/test"
)

// Only a file system without ACLs is passed over: an ACL that may not be read
// is an error, not "no ACL", though "restore --exact" passes over it
// (WithoutRefusedACLs), and over no other error.
func TestACERefusedReadIsAnError(t *testing.T) {
	rtest.OK(t, aceReadError(nil))
	for _, test := range []struct {
		errno           syscall.Errno
		noACLs, refused bool
	}{
		{syscall.ENOSYS, true, false}, {syscall.ENOTSUP, true, false}, {syscall.EINVAL, true, false},
		{syscall.EACCES, false, true}, {syscall.EPERM, false, true}, {syscall.EIO, false, false},
	} {
		read := &os.PathError{Op: "acl ACE_GETACL", Path: "f", Err: test.errno}
		err := aceReadError(read)
		if test.noACLs {
			rtest.OK(t, err)
			continue
		}
		rtest.Assert(t, errors.Is(err, test.errno), "expected %v, got %v", test.errno, err)
		rtest.Equals(t, read.Error(), err.Error())
		rtest.Assert(t, (WithoutRefusedACLs(err) == nil) == test.refused, "%v: refusal: %v", err, !test.refused)
		err = WithoutRefusedACLs(errors.Join(errors.Join(syscall.EBUSY, err), nil))
		rtest.Assert(t, errors.Is(err, syscall.EBUSY), "%v hides another error: %v", test.errno, err)
	}
}

func TestACEIsTrivial(t *testing.T) {
	// What ls -V shows ZFS on illumos giving a new 0644 file.
	const read, write = 0x1, 0x2 | 0x4 // read_data; write_data, append_data
	const attrs = aceReadAttributes | 0x8 | aceReadACL | 0x100000
	trivial := []aceEntry{
		{Who: 0xffffffff, Flags: aceOwner, Type: aceAccessAllowed,
			Mask: read | write | attrs | aceWriteAttributes | aceWriteNamedAttrs | aceWriteACL | aceWriteOwner},
		{Who: 0xffffffff, Flags: aceGroup | aceIdentifierGroup, Type: aceAccessAllowed, Mask: read | attrs},
		{Who: 0xffffffff, Flags: aceEveryone, Type: aceAccessAllowed, Mask: read | attrs},
	}
	rtest.Assert(t, aceIsTrivial(trivial), "ZFS's trivial ACL for 0644 not trivial")

	named := append([]aceEntry{{Who: 60001, Mask: read, Type: aceAccessAllowed}}, trivial...)
	rtest.Assert(t, !aceIsTrivial(named), "ACL with a named user is trivial")

	deny := append([]aceEntry{{Who: 10, Flags: aceIdentifierGroup, Mask: read, Type: aceAccessDenied}}, trivial...)
	rtest.Assert(t, !aceIsTrivial(deny), "ACL with a named group's deny entry is trivial")

	inherit := append([]aceEntry(nil), trivial...)
	inherit[2].Flags |= aceFileInherit
	rtest.Assert(t, !aceIsTrivial(inherit), "ACL with an inheritable entry is trivial")

	writeACL := append([]aceEntry(nil), trivial...)
	writeACL[2].Mask |= aceWriteACL
	rtest.Assert(t, !aceIsTrivial(writeACL), "everyone@ allowed write_acl is trivial")
}

// The ACL of every mode, for a file and a directory: as illumos'
// acl_trivial_create() builds them, and rustic_core's trivial() (its
// trivial_of_modes has the same digest, of the same JSON, a line each).  A
// backup leaves each out, though it be a directory's of a file or another
// mode's, the set-user-ID, set-group-ID and sticky bits said or not.
func TestACETrivialACL(t *testing.T) {
	digest := sha256.New()
	for mode := uint32(0); mode < 0o10000; mode++ {
		for _, dir := range []bool{false, true} {
			acl := aceTrivialACL(mode, dir)
			rtest.Assert(t, aceGivenByMode(acl, mode, dir), "%o, directory %v: not the mode's", mode, dir)
			rtest.Assert(t, aceGivenByMode(acl, mode, false), "%o, directory %v: not the mode's, of a file", mode, dir)
			rtest.Equals(t, mode&0o777, aceMode(acl))
			rtest.Assert(t, aceLeftOut(acl, mode^0o022, dir), "%o, directory %v: another mode's kept", mode, dir)
			rtest.Assert(t, aceIsTrivial(acl), "%o, directory %v: not trivial", mode, dir)
			if mode < 0o1000 {
				buf, err := json.Marshal(acl)
				rtest.OK(t, err)
				digest.Write(append(buf, '\n'))
			}
		}
	}
	rtest.Equals(t, "0ece452bcb57c318f2e51ef0398807c667fa6f6b7c34e5f6abf71272aaf4545e", hex.EncodeToString(digest.Sum(nil)))
}

// The modes of ACLs of three entries that each allow or deny owner@, group@ or
// everyone@ some of read, write and execute, a line each: as illumos' own
// zfs_mode_compute() makes them, compiled, and as rustic_core does
// (modes_of_acls).
func TestACEMode(t *testing.T) {
	var entries []aceEntry
	for _, flags := range []uint16{aceOwner, aceGroup | aceIdentifierGroup, aceEveryone} {
		for _, typ := range []uint16{aceAccessAllowed, aceAccessDenied} {
			for rights := range 8 {
				e := aceEntry{Flags: flags, Type: typ}
				if rights&4 != 0 {
					e.Mask |= aceReadData
				}
				if rights&2 != 0 {
					e.Mask |= aceWriteData
				}
				if rights&1 != 0 {
					e.Mask |= aceExecute
				}
				entries = append(entries, e)
			}
		}
	}
	digest := sha256.New()
	for _, a := range entries {
		for _, b := range entries {
			for _, c := range entries {
				_, _ = fmt.Fprintf(digest, "%o\n", aceMode([]aceEntry{a, b, c}))
			}
		}
	}
	rtest.Equals(t, "6d56f813aac0ee0027c1994b89beb2ec6c67f304d335206348eca31102130177", hex.EncodeToString(digest.Sum(nil)))
}

// illumosACLs are ACLs, each with its file's mode: whether a backup keeps it
// ("kept"), and whether one left it out before QA 33 all the same ("lost").
// The table is in BackOtter's rustic too (ACLS in rustic_core's
// illumos_acl.rs), since both record the same for a file.
const illumosACLs = `[{"what":"a new file","mode":"0644","acl":[
  {"who":4294967295,"mask":1966495,"flags":4096},
  {"who":4294967295,"mask":1179785,"flags":8256},
  {"who":4294967295,"mask":1179785,"flags":16384}]},
{"what":"a new directory","mode":"0755","dir":true,"acl":[
  {"who":4294967295,"mask":1966591,"flags":4096},
  {"who":4294967295,"mask":1179817,"flags":8256},
  {"who":4294967295,"mask":1179817,"flags":16384}]},
{"what":"a set-user-ID program","mode":"4755","acl":[
  {"who":4294967295,"mask":1966527,"flags":4096},
  {"who":4294967295,"mask":1179817,"flags":8256},
  {"who":4294967295,"mask":1179817,"flags":16384}]},
{"what":"a sticky directory","mode":"1777","dir":true,"acl":[
  {"who":4294967295,"mask":1966591,"flags":4096},
  {"who":4294967295,"mask":1179887,"flags":8256},
  {"who":4294967295,"mask":1179887,"flags":16384}]},
{"what":"a file its group may read less of than everyone","mode":"0604","acl":[
  {"who":4294967295,"mask":1,"flags":4096},
  {"who":4294967295,"mask":1,"flags":8256,"type":1},
  {"who":4294967295,"mask":1966495,"flags":4096},
  {"who":4294967295,"mask":1179784,"flags":8256},
  {"who":4294967295,"mask":1179785,"flags":16384}]},
{"what":"a new file, the ids of owner@, group@ and everyone@ not -1","mode":"0644","acl":[
  {"who":0,"mask":1966495,"flags":4096},
  {"who":0,"mask":1179785,"flags":8256},
  {"who":0,"mask":1179785,"flags":16384}]},
{"what":"a file made 0666 under umask 022 on Linux, with acltype=posix","mode":"0644","acl":[
  {"who":4294967295,"mask":1966495,"flags":4096},
  {"who":4294967295,"mask":1179791,"flags":8256},
  {"who":4294967295,"mask":1179791,"flags":16384}]},
{"what":"a directory made 0777 there","mode":"0755","dir":true,"acl":[
  {"who":4294967295,"mask":1966591,"flags":4096},
  {"who":4294967295,"mask":1179887,"flags":8256},
  {"who":4294967295,"mask":1179887,"flags":16384}]},
{"what":"a file made 0666 there by ZFS 2.2, which gives it a directory's entries","mode":"0644","acl":[
  {"who":4294967295,"mask":1966559,"flags":4096},
  {"who":4294967295,"mask":1179855,"flags":8256},
  {"who":4294967295,"mask":1179855,"flags":16384}]},
{"what":"a file made by ZFS 2.2 on Linux, with acltype=off","mode":"0644","acl":[
  {"who":4294967295,"mask":1966559,"flags":4096},
  {"who":4294967295,"mask":1179785,"flags":8256},
  {"who":4294967295,"mask":1179785,"flags":16384}]},
{"what":"a file made 0666 there in a directory that hands an entry down","mode":"0644","acl":[
  {"who":4294967295,"mask":1179785,"flags":8384},
  {"who":4294967295,"mask":1966495,"flags":4096},
  {"who":4294967295,"mask":1179791,"flags":8256},
  {"who":4294967295,"mask":1179791,"flags":16384}]},
{"what":"a log its group may only append to","mode":"0640","kept":true,"lost":true,"acl":[
  {"who":4294967295,"mask":1966495,"flags":4096},
  {"who":4294967295,"mask":1179789,"flags":8256},
  {"who":4294967295,"mask":1179784,"flags":16384}]},
{"what":"a directory its group may add files to, but not delete from","mode":"0770","dir":true,"kept":true,"lost":true,"acl":[
  {"who":4294967295,"mask":1966591,"flags":4096},
  {"who":4294967295,"mask":1179819,"flags":8256},
  {"who":4294967295,"mask":1179784,"flags":16384}]},
{"what":"a file with an entry for owner@ alone","mode":"0600","kept":true,"lost":true,"acl":[
  {"who":4294967295,"mask":1966495,"flags":4096}]},
{"what":"a file whose owner may not change its ACL","mode":"0644","kept":true,"lost":true,"acl":[
  {"who":4294967295,"mask":262144,"flags":4096,"type":1},
  {"who":4294967295,"mask":1966495,"flags":4096},
  {"who":4294967295,"mask":1179785,"flags":8256},
  {"who":4294967295,"mask":1179785,"flags":16384}]},
{"what":"a file whose owner isn't given write_owner","mode":"0644","kept":true,"lost":true,"acl":[
  {"who":4294967295,"mask":1442207,"flags":4096},
  {"who":4294967295,"mask":1179785,"flags":8256},
  {"who":4294967295,"mask":1179785,"flags":16384}]},
{"what":"a file whose entries its directory handed down","mode":"0644","kept":true,"lost":true,"acl":[
  {"who":4294967295,"mask":1966495,"flags":4224},
  {"who":4294967295,"mask":1179785,"flags":8384},
  {"who":4294967295,"mask":1179785,"flags":16512}]},
{"what":"a directory made before write implied delete_child","mode":"0755","dir":true,"kept":true,"lost":true,"acl":[
  {"who":4294967295,"mask":1966527,"flags":4096},
  {"who":4294967295,"mask":1179817,"flags":8256},
  {"who":4294967295,"mask":1179817,"flags":16384}]},
{"what":"a file with the six entries OpenSolaris gave one","mode":"0644","kept":true,"lost":true,"acl":[
  {"who":4294967295,"mask":32,"flags":4096,"type":1},
  {"who":4294967295,"mask":786711,"flags":4096},
  {"who":4294967295,"mask":38,"flags":8256,"type":1},
  {"who":4294967295,"mask":1,"flags":8256},
  {"who":4294967295,"mask":786742,"flags":16384,"type":1},
  {"who":4294967295,"mask":1179785,"flags":16384}]},
{"what":"a file user 60001 may read","mode":"0640","kept":true,"acl":[
  {"who":60001,"mask":1},
  {"who":4294967295,"mask":1966495,"flags":4096},
  {"who":4294967295,"mask":1179785,"flags":8256},
  {"who":4294967295,"mask":1179784,"flags":16384}]},
{"what":"a directory that hands entries down","mode":"0755","dir":true,"kept":true,"acl":[
  {"who":4294967295,"mask":1966591,"flags":4096},
  {"who":4294967295,"mask":1179817,"flags":8256},
  {"who":4294967295,"mask":1179817,"flags":16387}]}]`

// QA 33: what a backup records of each of illumosACLs, in its file's node and
// as an extended attribute's: nothing of the one its mode gives, or of a
// trivial one of another mode, which a restore would give the file; any other
// whole, with its SIDs.  Before, it left out any that aceIsTrivial calls so,
// and a restore gave the file the mode's: the group of a log it may only append
// to could no longer append.
func TestACLsAsABackupRecordsThem(t *testing.T) {
	var examples []struct {
		What string     `json:"what"`
		Mode string     `json:"mode"`
		Dir  bool       `json:"dir"`
		Kept bool       `json:"kept"`
		Lost bool       `json:"lost"`
		ACL  []aceEntry `json:"acl"`
	}
	rtest.OK(t, json.Unmarshal([]byte(illumosACLs), &examples))
	rtest.Equals(t, 21, len(examples))
	nameSIDs := func(acl []aceEntry) {
		for i := range acl {
			acl[i].SID = fmt.Sprintf("S-1-5-%d", acl[i].Mask)
		}
	}
	for _, e := range examples {
		t.Run(e.What, func(t *testing.T) {
			rtest.Equals(t, e.Kept && !e.Lost, !aceIsTrivial(e.ACL))
			var want []aceEntry
			if e.Kept {
				want = slices.Clone(e.ACL)
				nameSIDs(want)
			}

			mode, err := strconv.ParseUint(e.Mode, 8, 32)
			rtest.OK(t, err)
			node := &data.Node{Type: data.NodeTypeFile, Mode: os.FileMode(mode)}
			if e.Dir {
				node.Type = data.NodeTypeDir
			}
			rtest.OK(t, nodeRecordACL(node, slices.Clone(e.ACL), nameSIDs))
			var got []aceEntry
			ok, err := node.GenericAttribute(data.TypeIllumosACL, &got)
			rtest.OK(t, err)
			rtest.Equals(t, e.Kept, ok)
			rtest.Equals(t, want, got)

			if !e.Dir {
				rtest.Equals(t, want, aceRecorded(e.ACL, uint32(mode), false, nameSIDs))
			}
		})
	}
}

// QA 33: what a file with each of illumosACLs gets before chmod(2), where the
// snapshot's had none: the ACL its new mode gives, unless it has some mode's
// own, which chmod(2) replaces whole.  Before, each was left to chmod(2): under
// aclmode=restricted that failed for one whose owner@ is denied write_acl, or
// isn't given write_owner, and for one with a named or inheritable entry, which
// passthrough and groupmask kept, and the ACL stayed, on every restore.
func TestACLsOffBeforeChmod(t *testing.T) {
	var examples []struct {
		What string     `json:"what"`
		Dir  bool       `json:"dir"`
		Kept bool       `json:"kept"`
		ACL  []aceEntry `json:"acl"`
	}
	rtest.OK(t, json.Unmarshal([]byte(illumosACLs), &examples))
	// All of illumos' ace_trivial_common(): chmod(2) under restricted works on a
	// file whose ACL passes.
	chmodWorks := func(acl []aceEntry) bool {
		var allowed, denied uint32
		for _, e := range acl {
			switch {
			case e.Flags&aceOwner == 0:
			case e.Type == aceAccessDenied:
				denied |= e.Mask
			default:
				allowed |= e.Mask
			}
		}
		return aceIsTrivial(acl) && denied&aceOwnerOnlyAllowed == 0 && allowed&aceOwnerOnlyAllowed == aceOwnerOnlyAllowed
	}
	for _, e := range examples {
		t.Run(e.What, func(t *testing.T) {
			acl := aceBeforeChmod(e.ACL, 0o644, e.Dir)
			if acl == nil {
				acl = e.ACL
			}
			rtest.Assert(t, chmodWorks(acl), "chmod(2) fails")

			// The owner can still read and write it, until chmod(2).
			want := aceTrivialACL(0o640, false)
			if e.Dir {
				want = aceTrivialACL(0o740, true)
			}
			for mode := range uint32(0o1000) {
				if aceGivenByMode(e.ACL, mode, e.Dir) {
					want = nil
				}
			}
			rtest.Equals(t, want, aceBeforeChmod(e.ACL, 0o440, e.Dir))
			// What a backup records now, --exact counts as a difference.
			rtest.Assert(t, want != nil || !e.Kept, "stays")
		})
	}
	for mode := range uint32(0o1000) {
		for _, form := range []struct{ acl, dir bool }{{false, false}, {true, true}, {true, false}} {
			acl := aceTrivialACL(mode, form.acl)
			rtest.Assert(t, chmodWorks(acl), "%o %v: chmod(2) fails", mode, form)
			rtest.Assert(t, aceBeforeChmod(acl, 0o644, form.dir) == nil, "%o %v: replaced", mode, form)
		}
	}
	// UFS gives no entries.
	rtest.Assert(t, aceBeforeChmod(nil, 0o644, false) == nil, "an ACL for a file without")
}

func TestACESID(t *testing.T) {
	// The ACL of a file with usersid: and groupsid: entries (ls -V), as
	// illumos.acl keeps it.
	entries := []aceEntry{
		{Who: 2147483650, Mask: 1, SID: "S-1-5-21-1111-2222-3333-1004"},
		{Who: 2147483651, Mask: 2, Flags: aceIdentifierGroup, Type: aceAccessDenied, SID: "S-1-5-21-1111-2222-3333-1005"},
		{Who: 0xffffffff, Mask: 0x1e019f, Flags: aceOwner},
		{Who: 60001, Mask: 1},
	}
	const want = `[{"who":2147483650,"mask":1,"sid":"S-1-5-21-1111-2222-3333-1004"},` +
		`{"who":2147483651,"mask":2,"flags":64,"type":1,"sid":"S-1-5-21-1111-2222-3333-1005"},` +
		`{"who":4294967295,"mask":1966495,"flags":4096},{"who":60001,"mask":1}]`
	buf, err := json.Marshal(entries)
	rtest.OK(t, err)
	rtest.Equals(t, want, string(buf))
	var back []aceEntry
	rtest.OK(t, json.Unmarshal(buf, &back))
	rtest.Equals(t, entries, back)

	// A reader without "sid" (restic-bko before it) gets the numbers.
	var old []struct {
		Who   uint32 `json:"who"`
		Mask  uint32 `json:"mask"`
		Flags uint16 `json:"flags,omitempty"`
		Type  uint16 `json:"type,omitempty"`
	}
	rtest.OK(t, json.Unmarshal(buf, &old))
	rtest.Equals(t, 4, len(old))
	rtest.Equals(t, uint32(2147483651), old[1].Who)
	rtest.Equals(t, uint16(aceIdentifierGroup), old[1].Flags)

	// Which entries get a SID: ephemeral ids, not owner@, group@ or
	// everyone@ (whose who is -1).
	for i, named := range []bool{true, true, false, false} {
		rtest.Equals(t, named, aceNamesSID(entries[i]))
	}
	rtest.Assert(t, !aceNamesSID(aceEntry{Who: 0xffffffff, Flags: aceGroup | aceIdentifierGroup}), "group@ names a SID")
	rtest.Assert(t, !aceNamesSID(aceEntry{Who: illumosMaxUID}), "MAXUID names a SID")
}

func TestSplitSID(t *testing.T) {
	prefix, rid, err := splitSID("S-1-5-21-1111-2222-3333-1001")
	rtest.OK(t, err)
	rtest.Equals(t, "S-1-5-21-1111-2222-3333", prefix)
	rtest.Equals(t, uint32(1001), rid)

	prefix, rid, err = splitSID("S-1-5-32-544")
	rtest.OK(t, err)
	rtest.Equals(t, "S-1-5-32", prefix)
	rtest.Equals(t, uint32(544), rid)

	for _, sid := range []string{"", "S", "1001", "-1001", "S-1-5-21-", "S-1-5-21-x", "S-1-5-21-4294967296", "X-1-5-1"} {
		_, _, err := splitSID(sid)
		rtest.Assert(t, err != nil, "malformed SID %q split", sid)
	}
}
