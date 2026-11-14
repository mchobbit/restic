//go:build netbsd

package fs

import (
	"errors"
	"syscall"
)

// IsNotFollowed tells whether err is open(2)'s refusal, with O_NOFOLLOW, of
// a symbolic link: EFTYPE on NetBSD (ELOOP elsewhere).
func IsNotFollowed(err error) bool {
	return errors.Is(err, syscall.EFTYPE) || errors.Is(err, syscall.ELOOP)
}
