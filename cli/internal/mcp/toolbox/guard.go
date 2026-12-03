// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

// Package toolbox implements bounded, guarded requests to sandbox daemons.
package toolbox

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"syscall"
)

// NonPublicRanges is the exact deny list, including address-embedding tunnels.
// IPv4-mapped and well-known NAT64 addresses are unwrapped before testing.
var NonPublicRanges = []string{
	"0.0.0.0/8", "127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12",
	"192.168.0.0/16", "100.64.0.0/10", "169.254.0.0/16", "192.0.0.0/24",
	"198.18.0.0/15", "224.0.0.0/4", "240.0.0.0/4", "::/128", "::1/128",
	"fc00::/7", "fe80::/10", "fec0::/10", "ff00::/8", "::/96",
	"64:ff9b:1::/48", "2002::/16", "2001::/32",
	"::ffff:0:0:0/96", "192.88.99.0/24", "100::/64",
}

var deniedRanges = func() []netip.Prefix {
	out := make([]netip.Prefix, 0, len(NonPublicRanges))
	for _, raw := range NonPublicRanges {
		out = append(out, netip.MustParsePrefix(raw))
	}
	return out
}()

var (
	ErrPrivateDial = errors.New("this sandbox's proxy resolves to a private address, which this server does not reach; use --allow-private-dial for that range on daytona mcp or daytona mcp serve inside that network")
	ErrHTTPS       = errors.New("sandbox proxy requires HTTPS unless its address is admitted by the private-dial rule")
	// ErrProxiedHTTPName refuses plain HTTP to a host name through an HTTP
	// proxy, which resolves the name itself where the dial guard cannot see.
	ErrProxiedHTTPName = errors.New("this sandbox's proxy is a host name reached over plain HTTP through your HTTP proxy, which resolves it where this server cannot check the address; add the host to NO_PROXY, or serve the sandbox proxy over HTTPS")
	ErrURL             = errors.New("invalid sandbox toolbox URL")
	ErrQuiet           = errors.New("quiet toolbox reads are not supported")
)

type dialPolicy struct{ proxy, insecure bool }
type dialPolicyKey struct{}

func unwrap(addr netip.Addr) netip.Addr {
	addr = addr.Unmap().WithZone("")
	if netip.MustParsePrefix("64:ff9b::/96").Contains(addr) {
		bytes := addr.As16()
		return netip.AddrFrom4([4]byte{bytes[12], bytes[13], bytes[14], bytes[15]})
	}
	return addr
}

func private(addr netip.Addr) bool {
	for _, prefix := range deniedRanges {
		if prefix.Contains(unwrap(addr)) {
			return true
		}
	}
	return false
}

func (p *Pool) admitted(addr netip.Addr) bool {
	if p.privateAPI && private(addr) {
		return true
	}
	for _, prefix := range p.config.AllowPrivateDial {
		if prefix.Contains(addr) || prefix.Contains(unwrap(addr)) {
			return true
		}
	}
	return false
}

func (p *Pool) control(ctx context.Context, _, address string, _ syscall.RawConn) error {
	policy, _ := ctx.Value(dialPolicyKey{}).(dialPolicy)
	if policy.proxy {
		return nil
	}
	addrPort, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	addr := addrPort.Addr()
	admitted := p.admitted(addr)
	if private(addr) && !admitted {
		return ErrPrivateDial
	}
	if policy.insecure && !admitted {
		return ErrHTTPS
	}
	return nil
}

func privateAPI(ctx context.Context, raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return false
	}
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", u.Hostname())
	if err != nil || len(addresses) == 0 {
		return false
	}
	for _, address := range addresses {
		if !private(address) {
			return false
		}
	}
	return true
}
