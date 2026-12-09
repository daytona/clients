// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import "net/netip"

// IsNonPublicPrefix reports whether the dial guard refuses every address in p
// without a private-network exception. It uses the guard's own ranges and
// address unwrapping, including mapped IPv4 and well-known NAT64.
func IsNonPublicPrefix(p netip.Prefix) bool {
	if !p.IsValid() {
		return false
	}
	prefix := p.Masked()
	if addr := unwrap(prefix.Addr()); addr != prefix.Addr() {
		if prefix.Bits() < 96 {
			return false
		}
		prefix = netip.PrefixFrom(addr, prefix.Bits()-96)
	}
	overlaps := false
	for _, denied := range deniedRanges {
		if denied.Bits() <= prefix.Bits() && denied.Contains(prefix.Addr()) {
			return true
		}
		overlaps = overlaps || prefix.Overlaps(denied)
	}
	if !overlaps {
		return false
	}
	// A supernet may be covered by adjacent refused ranges, not just one.
	bits := prefix.Bits()
	addr := prefix.Addr().As16()
	offset := bits
	if prefix.Addr().Is4() {
		offset += 96
	}
	addr[offset/8] |= 1 << (7 - offset%8)
	right := netip.AddrFrom16(addr)
	if prefix.Addr().Is4() {
		right = right.Unmap()
	}
	return IsNonPublicPrefix(netip.PrefixFrom(prefix.Addr(), bits+1)) &&
		IsNonPublicPrefix(netip.PrefixFrom(right, bits+1))
}
