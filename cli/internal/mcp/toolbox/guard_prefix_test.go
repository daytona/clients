// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"net/netip"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNonPublicPrefixAcceptsEveryGuardRange(t *testing.T) {
	for _, raw := range NonPublicRanges {
		t.Run(raw, func(t *testing.T) {
			// Given / When.
			refused := IsNonPublicPrefix(netip.MustParsePrefix(raw))
			// Then: the flag's predicate agrees with the dial guard's list.
			require.True(t, refused)
		})
	}
}

func TestNonPublicPrefixRefusesInvalidPrefix(t *testing.T) {
	// Given / When.
	refused := IsNonPublicPrefix(netip.Prefix{})
	// Then.
	require.False(t, refused)
}
