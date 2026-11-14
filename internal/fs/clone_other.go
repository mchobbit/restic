//go:build !linux

package fs

import "os"

// cloneSupported tells whether cloneContents can clone at all here: only
// Linux's FICLONE is used, so CloneFile fails before touching anything,
// and BreakHardLink removes the name.
const cloneSupported = false

// cloneContents fails: only Linux's FICLONE is used.
func cloneContents(dst, _ *os.File) error {
	return &os.PathError{Op: "clone", Path: dst.Name(), Err: errCloneUnsupported}
}
