// SPDX-License-Identifier: AGPL-3.0-or-later

package netguard

import (
	"net"
	"net/netip"
	"strings"
)

// IsLoopbackListenAddr reports whether a host:port listen address explicitly binds
// only to loopback ("localhost", 127.0.0.0/8, ::1, or IPv4-mapped loopback).
// Wildcards ("", "0.0.0.0", "::", "*") and invalid addresses return false.
func IsLoopbackListenAddr(addr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return false
	}
	host = strings.TrimSpace(host)
	if host == "" || host == "0.0.0.0" || host == "::" || host == "*" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return ip.Unmap().IsLoopback()
}
