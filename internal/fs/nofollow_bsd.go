//go:build freebsd || dragonfly

package fs

import (
	"errors"
	"syscall"
)

// IsNotFollowed tells whether err is open(2)'s refusal, with O_NOFOLLOW, of
// a symbolic link: EMLINK on FreeBSD and DragonFly (ELOOP elsewhere).
func IsNotFollowed(err error) bool {
	return errors.Is(err, syscall.EMLINK) || errors.Is(err, syscall.ELOOP)
}
