// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"net/http"
	"net/netip"
	"strings"
)

// Caller returns the rightmost untrusted hop, or an invalid address when unknown.
// An untrusted TCP peer cannot author its address through forwarding headers.
func (p *Policy) Caller(r *http.Request) netip.Addr {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || peer.Addr().Zone() != "" {
		return netip.Addr{}
	}
	addr := peer.Addr().Unmap()
	if !p.trusts(addr) {
		return addr
	}
	var caller netip.Addr
	for _, line := range r.Header.Values("X-Forwarded-For") {
		for hop := range strings.SplitSeq(line, ",") {
			addr, err := netip.ParseAddr(strings.TrimSpace(hop))
			if err != nil || addr.Zone() != "" {
				return netip.Addr{}
			}
			addr = addr.Unmap()
			if !p.trusts(addr) {
				caller = addr
			}
		}
	}
	return caller
}

func (p *Policy) trusts(addr netip.Addr) bool {
	for _, prefix := range p.trustedProxies {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}
