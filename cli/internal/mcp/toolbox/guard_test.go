// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"context"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDialGuardRanges(t *testing.T) {
	// Given: the exact security contract, independent of Go's unicast predicates.
	want := []string{
		"0.0.0.0/8", "127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12",
		"192.168.0.0/16", "100.64.0.0/10", "169.254.0.0/16", "192.0.0.0/24",
		"198.18.0.0/15", "224.0.0.0/4", "240.0.0.0/4", "::/128", "::1/128",
		"fc00::/7", "fe80::/10", "fec0::/10", "ff00::/8", "::/96",
		"64:ff9b:1::/48", "2002::/16", "2001::/32",
		"::ffff:0:0:0/96", "192.88.99.0/24", "100::/64",
	}
	// When / Then: every named range is denied and no range silently disappears.
	require.Equal(t, want, NonPublicRanges)
	for _, raw := range want {
		prefix := netip.MustParsePrefix(raw)
		require.True(t, private(prefix.Addr()), raw)
	}
}

func TestDialGuardUnwrapsEmbeddedIPv4(t *testing.T) {
	for _, raw := range []string{"::ffff:10.1.2.3", "64:ff9b::a01:203", "fd00:ec2::254", "2002:a01:203::1", "2001::1", "fe80::1%eth0"} {
		t.Run(raw, func(t *testing.T) {
			// Given / When / Then: mapped, NAT64 and tunneled private destinations.
			require.True(t, private(netip.MustParseAddr(raw)))
		})
	}
	for _, raw := range []string{"8.8.8.8", "::ffff:8.8.8.8", "64:ff9b::808:808", "2606:4700::1111"} {
		t.Run(raw, func(t *testing.T) { require.False(t, private(netip.MustParseAddr(raw))) })
	}
}

func TestDialGuardExemptsOnlyConfiguredRange(t *testing.T) {
	// Given.
	pool := NewPool(t.Context(), Config{AllowPrivateDial: []netip.Prefix{netip.MustParsePrefix("10.20.0.0/16")}})
	defer pool.CloseIdleConnections()
	// When / Then.
	require.NoError(t, pool.control(t.Context(), "tcp4", "10.20.1.1:443", nil))
	require.ErrorIs(t, pool.control(t.Context(), "tcp4", "10.21.1.1:443", nil), ErrPrivateDial)
	require.ErrorIs(t, pool.control(context.WithValue(t.Context(), dialPolicyKey{}, dialPolicy{insecure: true}), "tcp4", "8.8.8.8:80", nil), ErrHTTPS)
}

func TestPrivateAPIExemptionAppliesOnlyToStdio(t *testing.T) {
	for _, stdio := range []bool{false, true} {
		t.Run(map[bool]string{false: "http", true: "stdio"}[stdio], func(t *testing.T) {
			// Given.
			pool := NewPool(t.Context(), Config{Stdio: stdio, APIURL: "http://127.0.0.1:8080"})
			defer pool.CloseIdleConnections()
			// When.
			err := pool.control(t.Context(), "tcp4", "10.2.3.4:443", nil)
			// Then.
			if stdio {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrPrivateDial)
			}
		})
	}
}
