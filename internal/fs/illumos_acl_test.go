package fs

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"testing"

	rtest "github.com/restic/restic/internal/test"
)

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
// backup leaves each out, the set-user-ID, set-group-ID and sticky bits said
// or not.
func TestACETrivialACL(t *testing.T) {
	digest := sha256.New()
	for mode := uint32(0); mode < 0o10000; mode++ {
		for _, dir := range []bool{false, true} {
			acl := aceTrivialACL(mode, dir)
			rtest.Assert(t, aceGivenByMode(acl, mode, dir), "%o, directory %v: not the mode's", mode, dir)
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

// QA 33: a backup leaves out the ACL the mode gives, and no other.  Before,
// it left out any that aceIsTrivial calls so, and a restore gave the file the
// mode's: the group of a log it may only append to could no longer append.
func TestACEGivenByMode(t *testing.T) {
	var examples []struct {
		What string     `json:"what"`
		Mode string     `json:"mode"`
		Dir  bool       `json:"dir"`
		Kept bool       `json:"kept"`
		Lost bool       `json:"lost"`
		ACL  []aceEntry `json:"acl"`
	}
	rtest.OK(t, json.Unmarshal([]byte(illumosACLs), &examples))
	rtest.Equals(t, 16, len(examples))
	for _, e := range examples {
		t.Run(e.What, func(t *testing.T) {
			mode, err := strconv.ParseUint(e.Mode, 8, 32)
			rtest.OK(t, err)
			rtest.Equals(t, e.Kept, !aceGivenByMode(e.ACL, uint32(mode), e.Dir))
			rtest.Equals(t, e.Kept && !e.Lost, !aceIsTrivial(e.ACL))
		})
	}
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
