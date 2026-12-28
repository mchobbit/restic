//go:build !illumos

package fs

import "github.com/restic/restic/internal/data"

// ClearACLs does nothing here: only illumos' ACLs come off before the mode
// (attrs_illumos.go).
func ClearACLs(_ *data.Node, _ string) (refused bool) { return false }

// UnreadACLs has nothing to say here, as ClearACLs does nothing.
func UnreadACLs(_ *data.Node, _ string) error { return nil }
