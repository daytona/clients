// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

// Package macguard holds the reservation policy shared by both MCP tool surfaces.
package macguard

import (
	"context"
	"strings"
)

// Reservation is the reservation metadata needed to authorize a Mac start or
// to find the region that owns a reservation.
type Reservation struct{ ID, Region, Status string }

// Page is an adapter-owned projection, independent of its HTTP decoding policy.
type Page struct {
	Reservations []Reservation
	NextCursor   string
}

// Available scans for live capacity in the target region. Cursor cycles fail
// closed; the adapter propagates the call's context to every page read.
func Available(ctx context.Context, region string, read func(context.Context, string) (Page, error)) (bool, error) {
	found, err := scan(ctx, read, func(reservation Reservation) bool {
		if reservation.Region != region {
			return false
		}
		switch reservation.Status {
		case "pending_charge", "pending_mac", "active":
			return true
		}
		return false
	})
	return found != nil, err
}

// RegionOf returns the region of the reservation whose canonical UUID is id,
// or "" when no page lists it.
func RegionOf(ctx context.Context, id string, read func(context.Context, string) (Page, error)) (string, error) {
	found, err := scan(ctx, read, func(reservation Reservation) bool {
		return strings.EqualFold(reservation.ID, id)
	})
	if found == nil {
		return "", err
	}
	return found.Region, err
}

// scan returns the first listed reservation that match accepts. Cursor
// cycles end the scan with no match.
func scan(ctx context.Context, read func(context.Context, string) (Page, error), match func(Reservation) bool) (*Reservation, error) {
	cursor := ""
	seen := make(map[string]bool)
	for {
		page, err := read(ctx, cursor)
		if err != nil {
			return nil, err
		}
		for _, reservation := range page.Reservations {
			if match(reservation) {
				return &reservation, nil
			}
		}
		if page.NextCursor == "" || seen[page.NextCursor] {
			return nil, nil
		}
		seen[page.NextCursor], cursor = true, page.NextCursor
	}
}
