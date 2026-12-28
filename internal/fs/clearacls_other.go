//go:build !illumos

package fs

import "github.com/restic/restic/internal/data"

// ClearACLs does nothing here: only illumos' ACLs come off before the mode
// (attrs_illumos.go).
func ClearACLs(_ *data.Node, _ string) error { return nil }
