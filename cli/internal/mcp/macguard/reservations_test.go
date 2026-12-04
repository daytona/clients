// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package macguard

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAvailableRequiresLiveCapacityInTargetRegion(t *testing.T) {
	for _, tc := range []struct {
		status, region string
		allowed        bool
	}{
		{"active", "target", true},
		{"pending_charge", "target", true},
		{"pending_mac", "target", true},
		{"ended", "target", false},
		{"failed", "target", false},
		{"future-status", "target", false},
		{"active", "other", false},
	} {
		t.Run(tc.status+"/"+tc.region, func(t *testing.T) {
			// Given.
			read := func(context.Context, string) (Page, error) {
				return Page{Reservations: []Reservation{{Region: tc.region, Status: tc.status}}}, nil
			}
			// When.
			found, err := Available(t.Context(), "target", read)
			// Then.
			require.NoError(t, err)
			require.Equal(t, tc.allowed, found)
		})
	}
}

func TestAvailableStopsOnCursorCycle(t *testing.T) {
	// Given.
	var cursors []string
	read := func(_ context.Context, cursor string) (Page, error) {
		cursors = append(cursors, cursor)
		return Page{NextCursor: "repeat"}, nil
	}
	// When.
	found, err := Available(t.Context(), "target", read)
	// Then.
	require.NoError(t, err)
	require.False(t, found)
	require.Equal(t, []string{"", "repeat"}, cursors)
}
