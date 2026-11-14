//go:build !freebsd && !dragonfly && !netbsd

package fs

import (
	"errors"
	"syscall"
)

// IsNotFollowed tells whether err is open(2)'s refusal, with O_NOFOLLOW, of
// a symbolic link: ELOOP, as POSIX has it.  BackOtter: FreeBSD and
// DragonFly give EMLINK, NetBSD EFTYPE (nofollow_bsd.go, nofollow_netbsd.go).
func IsNotFollowed(err error) bool {
	return errors.Is(err, syscall.ELOOP)
}
