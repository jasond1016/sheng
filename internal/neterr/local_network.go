package neterr

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"runtime"
	"strings"
)

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// WrapDialError formats a dial/HTTP connection failure, adding macOS Local Network
// privacy guidance when a LAN target is blocked by Sequoia+ network privacy controls.
func WrapDialError(prefix, endpoint string, err error) error {
	if err == nil {
		return nil
	}
	return wrapDialError(runtime.GOOS, prefix, endpoint, err)
}

func wrapDialError(goos, prefix, endpoint string, err error) error {
	if goos == "darwin" && isLocalNetworkBlockedErr(err) && isLocalNetworkTarget(endpoint, err) {
		return fmt.Errorf("%s：macOS 可能拦截了本地网络访问，请在「系统设置 → 隐私与安全性 → 本地网络」中允许本应用（若已开启请关闭后重开，并使用 .app 运行）(%w)", prefix, err)
	}
	return fmt.Errorf("%s: %w", prefix, err)
}

func isLocalNetworkBlockedErr(err error) bool {
	if isLocalNetworkBlockedErrno(err) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no route to host") || strings.Contains(msg, "operation not permitted")
}

func isLocalNetworkTarget(endpoint string, err error) bool {
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Addr != nil {
		if addr, ok := parseNetAddr(opErr.Addr); ok {
			return isLocalNetworkAddr(addr)
		}
	}
	return isLocalNetworkHost(extractEndpointHost(endpoint))
}

func parseNetAddr(a net.Addr) (netip.Addr, bool) {
	switch v := a.(type) {
	case *net.TCPAddr:
		if addr, ok := netip.AddrFromSlice(v.IP); ok {
			return addr, true
		}
	case *net.UDPAddr:
		if addr, ok := netip.AddrFromSlice(v.IP); ok {
			return addr, true
		}
	}
	host, _, err := net.SplitHostPort(a.String())
	if err != nil {
		host = a.String()
	}
	host = strings.Trim(strings.TrimSpace(host), "[]")
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr, true
}

func extractEndpointHost(endpoint string) string {
	s := strings.TrimSpace(endpoint)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil {
			return u.Hostname()
		}
		return ""
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		return strings.Trim(host, "[]")
	}
	return strings.Trim(s, "[]")
}

func isLocalNetworkHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return false
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return isLocalNetworkAddr(addr)
	}
	return strings.HasSuffix(host, ".local") || !strings.Contains(host, ".")
}

func isLocalNetworkAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsLoopback() || addr.IsUnspecified() {
		return false
	}
	return addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || cgnatPrefix.Contains(addr)
}
