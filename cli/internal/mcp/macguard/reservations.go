// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

// Package macguard holds the reservation policy shared by both MCP tool surfaces.
package macguard

import "context"

// Reservation is the reservation metadata needed to authorize a Mac start.
type Reservation struct{ Region, Status string }

// Page is an adapter-owned projection, independent of its HTTP decoding policy.
type Page struct {
	Reservations []Reservation
	NextCursor   string
}

// Available scans for live capacity in the target region. Cursor cycles fail
// closed; the adapter propagates the call's context to every page read.
func Available(ctx context.Context, region string, read func(context.Context, string) (Page, error)) (bool, error) {
	cursor := ""
	seen := make(map[string]bool)
	for {
		page, err := read(ctx, cursor)
		if err != nil {
			return false, err
		}
		for _, reservation := range page.Reservations {
			if reservation.Region != region {
				continue
			}
			switch reservation.Status {
			case "pending_charge", "pending_mac", "active":
				return true, nil
			}
		}
		if page.NextCursor == "" || seen[page.NextCursor] {
			return false, nil
		}
		seen[page.NextCursor], cursor = true, page.NextCursor
	}
}
