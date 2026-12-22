//go:build darwin

package neterr

import (
	"errors"
	"syscall"
)

func isLocalNetworkBlockedErrno(err error) bool {
	return errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.EPERM)
}
