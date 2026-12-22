//go:build !darwin

package neterr

func isLocalNetworkBlockedErrno(error) bool {
	return false
}
