//go:build !windows

package fs

import (
	"os"
	"path/filepath"
	"testing"

	rtest "github.com/restic/restic/internal/test"
)

// Opening a symbolic link with O_NOFOLLOW fails with the error
// IsNotFollowed tells, whatever the system calls it.
func TestIsNotFollowed(t *testing.T) {
	dir := rtest.TempDir(t)
	link := filepath.Join(dir, "link")
	rtest.OK(t, os.WriteFile(filepath.Join(dir, "f"), []byte("f"), 0o644))
	rtest.OK(t, os.Symlink("f", link))
	_, err := OpenFile(link, O_CREATE|O_WRONLY|O_NOFOLLOW, 0o600)
	rtest.Assert(t, err != nil && IsNotFollowed(err), "not a refused symlink: %v", err)
	rtest.Assert(t, !IsNotFollowed(os.ErrNotExist), "ENOENT taken for a refused symlink")
}
