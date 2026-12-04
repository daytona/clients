// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPolicyCallerTrustBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, peer, expected string
		forwarded            []string
	}{
		{"direct peer", "192.0.2.1:1234", "192.0.2.1", nil},
		{"direct spoofed chain", "192.0.2.1:1234", "192.0.2.1", []string{"198.51.100.1, 10.1.0.5"}},
		{"direct malformed chain", "192.0.2.1:1234", "192.0.2.1", []string{"junk"}},
		{"direct private peer", "10.2.0.5:1234", "10.2.0.5", []string{"198.51.100.1"}},
		{"direct IPv6", "[2001:db8::1]:1234", "2001:db8::1", nil},
		{"mapped direct peer", "[::ffff:192.0.2.1]:1234", "192.0.2.1", nil},
		{"trusted single hop", "10.1.0.2:1234", "192.0.2.1", []string{"192.0.2.1"}},
		{"spoofed left hop", "10.1.0.2:1234", "192.0.2.1", []string{"198.51.100.1, 192.0.2.1, 10.1.0.5"}},
		{"multiple header lines", "10.1.0.2:1234", "192.0.2.1", []string{"198.51.100.1", "192.0.2.1, 10.1.0.5"}},
		{"IPv6 trusted peer", "[fd00::2]:1234", "2001:db8::1", []string{"2001:db8::1, fd00::3"}},
		{"mapped trusted peer", "[::ffff:10.1.0.2]:1234", "192.0.2.1", []string{"::ffff:192.0.2.1, ::ffff:10.1.0.5"}},
		{"private untrusted hop", "10.1.0.2:1234", "10.2.0.5", []string{"192.0.2.1, 10.2.0.5"}},
		{"whitespace", "10.1.0.2:1234", "192.0.2.1", []string{" 192.0.2.1 ,\t10.1.0.5 "}},
		{"missing header", "10.1.0.2:1234", "", nil},
		{"empty header", "10.1.0.2:1234", "", []string{""}},
		{"all trusted", "10.1.0.2:1234", "", []string{"10.1.0.3, fd00::3"}},
		{"malformed right hop", "10.1.0.2:1234", "", []string{"192.0.2.1, junk"}},
		{"malformed left hop", "10.1.0.2:1234", "192.0.2.1", []string{"junk, 192.0.2.1"}},
		{"trailing comma", "10.1.0.2:1234", "", []string{"192.0.2.1,"}},
		{"leading comma", "10.1.0.2:1234", "192.0.2.1", []string{",192.0.2.1"}},
		{"empty header line", "10.1.0.2:1234", "192.0.2.1", []string{"", "192.0.2.1"}},
		{"hop with port", "10.1.0.2:1234", "", []string{"192.0.2.1:4321"}},
		{"bracketed hop", "10.1.0.2:1234", "", []string{"[2001:db8::1]"}},
		{"zoned hop", "10.1.0.2:1234", "", []string{"fe80::1%eth0"}},
		{"unknown hop", "10.1.0.2:1234", "", []string{"unknown"}},
		{"hostname hop", "10.1.0.2:1234", "", []string{"caller.example"}},
		{"empty peer", "", "", []string{"192.0.2.1"}},
		{"bare peer", "192.0.2.1", "", nil},
		{"hostname peer", "caller.example:1234", "", nil},
		{"invalid peer port", "192.0.2.1:99999", "", nil},
		{"zoned peer", "[fe80::1%eth0]:1234", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given.
			p, err := NewPolicy(PolicyConfig{TrustedProxies: []netip.Prefix{
				netip.MustParsePrefix("10.1.0.0/16"), netip.MustParsePrefix("fd00::/64"),
			}})
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "http://localhost/mcp", nil)
			req.RemoteAddr = tc.peer
			for _, line := range tc.forwarded {
				req.Header.Add("X-Forwarded-For", line)
			}
			req.Header.Set("X-Daytona-Client-IP", "198.51.100.99")
			req.Header.Set("X-Real-IP", "198.51.100.99")
			req.Header.Set("Forwarded", "for=198.51.100.99")

			// When.
			caller := p.Caller(req)

			// Then: unverified headers never substitute for an unknown address.
			if tc.expected == "" {
				require.False(t, caller.IsValid())
			} else {
				require.Equal(t, netip.MustParseAddr(tc.expected), caller)
			}
		})
	}
}

func TestPolicyOwnsNormalizedProxyPrefixes(t *testing.T) {
	// Given: mapped IPv4 prefixes and a retained mutable configuration slice.
	prefixes := []netip.Prefix{netip.MustParsePrefix("::ffff:10.1.0.5/112")}
	p, err := NewPolicy(PolicyConfig{TrustedProxies: prefixes})
	require.NoError(t, err)
	prefixes[0] = netip.MustParsePrefix("192.0.2.0/24")
	req := httptest.NewRequest(http.MethodPost, "http://localhost/mcp", nil)
	req.RemoteAddr = "[::ffff:10.1.0.2]:1234"
	req.Header.Set("X-Forwarded-For", "192.0.2.1")

	// When.
	caller := p.Caller(req)

	// Then.
	require.Equal(t, netip.MustParseAddr("192.0.2.1"), caller)
}

func TestPolicyWithNoTrustedProxiesIgnoresForwardedChain(t *testing.T) {
	// Given.
	p, err := NewPolicy(PolicyConfig{})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "http://localhost/mcp", nil)
	req.RemoteAddr = "10.1.0.2:1234"
	req.Header.Set("X-Forwarded-For", "192.0.2.1")

	// When.
	caller := p.Caller(req)

	// Then.
	require.Equal(t, netip.MustParseAddr("10.1.0.2"), caller)
}
