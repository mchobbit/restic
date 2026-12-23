package data_test

import (
	"context"
	"testing"
	"time"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/repository"
	rtest "github.com/restic/restic/internal/test"
)

func TestNewSnapshot(t *testing.T) {
	paths := []string{"/home/foobar"}

	_, err := data.NewSnapshot(paths, nil, "foo", time.Now())
	rtest.OK(t, err)
}

func TestTagList(t *testing.T) {
	paths := []string{"/home/foobar"}
	tags := []string{""}

	sn, _ := data.NewSnapshot(paths, nil, "foo", time.Now())

	r := sn.HasTags(tags)
	rtest.Assert(t, r, "Failed to match untagged snapshot")
}

func TestLoadJSONUnpacked(t *testing.T) {
	repository.TestAllVersions(t, testLoadJSONUnpacked)
}

func testLoadJSONUnpacked(t *testing.T, version uint) {
	repo, _, _ := repository.TestRepositoryWithVersion(t, version)

	// archive a snapshot
	sn := data.Snapshot{}
	sn.Hostname = "foobar"
	sn.Username = "test!"

	id, err := data.SaveSnapshot(context.TODO(), repo, &sn)
	rtest.OK(t, err)

	// restore
	sn2, err := data.LoadSnapshot(context.TODO(), repo, id)
	rtest.OK(t, err)

	rtest.Equals(t, sn.Hostname, sn2.Hostname)
	rtest.Equals(t, sn.Username, sn2.Username)
}

// BackOtter: a snapshot restic-bko or rustic-bko wrote is told apart from
// stock restic's and stock rustic's by its program version.
func TestSnapshotFromBackOtter(t *testing.T) {
	for version, want := range map[string]bool{
		"restic 0.19.1+backotter.3":  true,
		"rustic v0.11.4+backotter.3": true,
		"restic 0.18.1":              false,
		"rustic v0.11.0":             false,
		"":                           false,
	} {
		rtest.Equals(t, want, (&data.Snapshot{ProgramVersion: version}).FromBackOtter())
	}
	var none *data.Snapshot
	rtest.Assert(t, !none.FromBackOtter(), "nil snapshot from BackOtter")
}

// QA 33: which snapshots may lack an illumos ACL their file had: those of
// BackOtter's up to the last versions that left some out, any whose version
// doesn't say, and any other program's.  rustic_core has the same versions
// (snapshots_that_may_lack_acls).
func TestSnapshotMayLackACLs(t *testing.T) {
	for version, want := range map[string]bool{
		"restic 0.19.1+backotter.12":    true,
		"restic 0.20.0+backotter.4":     true,
		"restic 0.20.0+backotter.5":     false,
		"restic 0.20.0+backotter.10":    false,
		"restic 0.20.1+backotter.1":     false,
		"rustic 0.11.4+backotter.12":    true,
		"rustic 0.12.0+backotter.9":     true,
		"rustic v0.12.0+backotter.10":   true,
		"rustic 0.12.0+backotter.11":    false,
		"rustic v0.13.0+backotter.1":    false,
		"rustic 1.0.0+backotter.1":      false,
		"rustic 0.13.0-dev+backotter.1": true,
		"another 1.0.0+backotter.1":     true,
		"restic 0.21.0":                 true,
		"rustic 0.13.0":                 true,
		"":                              true,
	} {
		got := (&data.Snapshot{ProgramVersion: version}).MayLackACLs()
		rtest.Assert(t, got == want, "%q: may lack ACLs %v, want %v", version, got, want)
	}
	var none *data.Snapshot
	rtest.Assert(t, none.MayLackACLs(), "nil snapshot has every ACL")
}
