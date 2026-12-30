// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package macguard

import (
	"context"
	"errors"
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

func TestRegionOfMatchesTheIDOnAnyPage(t *testing.T) {
	// Given.
	pages := map[string]Page{
		"":     {Reservations: []Reservation{{ID: "other", Region: "earth"}}, NextCursor: "next"},
		"next": {Reservations: []Reservation{{ID: "7A1C2E34-5B6D-4E8F-9A0B-1C2D3E4F5A6B", Region: "eu-fra-1"}}},
	}
	read := func(_ context.Context, cursor string) (Page, error) { return pages[cursor], nil }
	// When.
	region, err := RegionOf(t.Context(), "7a1c2e34-5b6d-4e8f-9a0b-1c2d3e4f5a6b", read)
	// Then.
	require.NoError(t, err)
	require.Equal(t, "eu-fra-1", region)
}

func TestRegionOfReportsAReadFailure(t *testing.T) {
	// Given.
	failure := errors.New("unavailable")
	read := func(context.Context, string) (Page, error) { return Page{}, failure }
	// When.
	region, err := RegionOf(t.Context(), "id", read)
	// Then.
	require.ErrorIs(t, err, failure)
	require.Empty(t, region)
}
