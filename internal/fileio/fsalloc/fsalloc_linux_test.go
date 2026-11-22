//go:build linux

package fsalloc

import "testing"

// TestAllocatesType: btrfs allocates only a NOCOW file, bcachefs none, the
// others every file (ZFS too: fileHoles leaves its holes alone).
func TestAllocatesType(t *testing.T) {
	for _, c := range []struct {
		name  string
		typ   uint32
		nocow bool
		want  bool
	}{
		{"btrfs", btrfsSuperMagic, false, false},
		{"btrfs NOCOW", btrfsSuperMagic, true, true},
		{"bcachefs", bcachefsSuperMagic, false, false},
		{"bcachefs nocow", bcachefsSuperMagic, true, false},
		{"ext4", 0xef53, false, true},
		{"XFS", 0x58465342, false, true},
		{"ZFS", 0x2fc12fc1, false, true}, // ZFS_SUPER_MAGIC
	} {
		if got := allocatesType(c.typ, func() bool { return c.nocow }); got != c.want {
			t.Errorf("%v: allocates %v, want %v", c.name, got, c.want)
		}
	}
}
