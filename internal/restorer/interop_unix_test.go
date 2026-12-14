//go:build !windows

package restorer

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/repository"
	"github.com/restic/restic/internal/restic"
	rtest "github.com/restic/restic/internal/test"
)

// rustic stores the directories above an --as-path, and a file read from
// stdin, without a uid or a gid, and the stdin file without a mode or an
// inode number either.  rustic's restore leaves such a node's owner alone and
// gives such a file the mode a new one gets; so must restic's.  The trees
// here are the JSON rustic writes.
func TestRestoreRusticOwnerlessNodes(t *testing.T) {
	repo := repository.TestRepository(t)
	var root restic.ID
	rtest.OK(t, repo.WithBlobUploader(context.Background(), func(ctx context.Context, uploader restic.BlobSaverWithAsync) error {
		tree := func(nodes string) string {
			id, _, _, err := uploader.SaveBlob(ctx, restic.TreeBlob, []byte(`{"nodes":[`+nodes+`]}`+"\n"), restic.ID{}, false)
			rtest.OK(t, err)
			return id.String()
		}
		dump := saveFile(t, uploader, "test\n").String()
		docs := tree(``)
		m := tree(`{"name":"docs","type":"dir","mode":493,"subtree":"` + docs + `"}`)
		home := tree(`{"name":"m","type":"dir","mode":493,"subtree":"` + m + `"}`)
		var err error
		root, err = restic.ParseID(tree(`{"name":"db.dump","type":"file","size":5,"content":["` + dump + `"]},` +
			`{"name":"home","type":"dir","mode":493,"subtree":"` + home + `"}`))
		return err
	}))
	sn, err := data.NewSnapshot([]string{"test"}, nil, "", time.Now())
	rtest.OK(t, err)
	sn.Tree = &root
	sn.ProgramVersion = "rustic v0.12.0" + data.BackOtterBuild + ".4"

	// The directories are there already, with owners of their own.  Only
	// root can give them another owner, and only root's restore changes one
	// (a plain user's unshare --map-root-user --map-auto will do).
	dst := rtest.TempDir(t)
	dirs := []string{"home", "home/m"}
	isRoot := os.Geteuid() == 0
	for _, dir := range dirs {
		rtest.OK(t, os.MkdirAll(filepath.Join(dst, dir), 0o700))
		if isRoot {
			rtest.OK(t, os.Chown(filepath.Join(dst, dir), 1000, 1000))
		}
	}

	res := NewRestorer(repo, sn, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err = res.RestoreTo(ctx, dst)
	rtest.OK(t, err)

	t.Run("StdinMode", func(t *testing.T) {
		fi, err := os.Lstat(filepath.Join(dst, "db.dump"))
		rtest.OK(t, err)
		rtest.Assert(t, fi.Mode().Perm()&0o600 == 0o600,
			"a stdin file, which has no mode in its node, restored with mode %#o", fi.Mode().Perm())
	})
	t.Run("Owners", func(t *testing.T) {
		if !isRoot {
			t.Skip("needs root to give the directories another owner")
		}
		for _, dir := range dirs {
			fi, err := os.Lstat(filepath.Join(dst, dir))
			rtest.OK(t, err)
			st := fi.Sys().(*syscall.Stat_t)
			if st.Uid != 1000 || st.Gid != 1000 {
				t.Errorf("%v, whose node has no owner, was %d:%d, now %d:%d", dir, 1000, 1000, st.Uid, st.Gid)
			}
		}
	})
}
