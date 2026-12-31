package agentwire

import (
	"errors"
	"net/netip"
	"strings"
)

// MiddlewareHost strips one matching pair of brackets around a literal IPv6
// address only. Preserve the address text and existing host policy. In
// particular, do not reinterpret bracketed DNS names, IPv4, ports or zones.
func MiddlewareHost(host string) (string, error) {
	if !strings.ContainsAny(host, "[]") {
		return host, nil
	}
	invalid := errors.New("请填写有效的 IPv6 地址，端口单独填写")
	if !strings.HasPrefix(host, "[") || !strings.HasSuffix(host, "]") {
		return "", invalid
	}
	literal := host[1 : len(host)-1]
	addr, err := netip.ParseAddr(literal)
	if err != nil || !addr.Is6() || addr.Zone() != "" {
		return "", invalid
	}
	return literal, nil
}
