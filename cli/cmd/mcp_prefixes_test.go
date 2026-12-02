// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

func TestMCPServeRejectsUniversalTrustedProxyBeforeNetwork(t *testing.T) {
	for _, prefix := range []string{"0.0.0.0/0", "::/0", "::ffff:0.0.0.0/96"} {
		t.Run(prefix, func(t *testing.T) {
			// Given.
			t.Setenv("DAYTONA_MCP_OAUTH_ISSUER", "https://auth.example")
			t.Setenv("DAYTONA_MCP_RELAY_SECRET", "")
			var requested atomic.Bool
			upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				requested.Store(true)
			}))
			defer upstream.Close()
			root := NewRoot(&bytes.Buffer{}, &bytes.Buffer{})
			root.SetArgs([]string{"--api-url", upstream.URL, "mcp", "serve", "--trusted-proxy", prefix})
			// When.
			err := root.ExecuteContext(t.Context())
			// Then.
			require.ErrorContains(t, err, "--trusted-proxy")
			require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
			require.False(t, requested.Load())
		})
	}
}

func TestMCPPrivateDial(t *testing.T) {
	for _, raw := range []string{
		"8.8.8.0/24", "128.0.0.0/1", "10.0.0.0/7", "2000::/3",
		"::ffff:8.8.8.0/120", "64:ff9b::808:800/120", "64:ff9b::/95",
	} {
		t.Run(raw, func(t *testing.T) {
			// Given / When.
			_, err := mcpPrivateDial([]string{raw})
			// Then.
			require.ErrorContains(t, err, "--allow-private-dial")
			require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
		})
	}
}

func TestMCPPrivateDialAcceptsGuardedAddresses(t *testing.T) {
	for raw, want := range map[string]string{
		"10.20.0.1/16": "10.20.0.0/16", "127.0.0.1/32": "127.0.0.1/32", "100.64.0.0/10": "100.64.0.0/10",
		"fc00::/7": "fc00::/7", "224.0.0.0/3": "224.0.0.0/3", "64:ff9b::a00:0/104": "64:ff9b::a00:0/104",
		// The dial guard compares IPv4 addresses unmapped.
		"::ffff:10.0.0.0/104": "10.0.0.0/8",
	} {
		t.Run(raw, func(t *testing.T) {
			// Given / When.
			got, err := mcpPrivateDial([]string{raw})
			// Then.
			require.NoError(t, err)
			require.Equal(t, []netip.Prefix{netip.MustParsePrefix(want)}, got)
		})
	}
}
