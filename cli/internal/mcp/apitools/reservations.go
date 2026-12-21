// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
	"github.com/daytona/clients/cli/internal/mcp/macguard"
	"github.com/daytona/clients/cli/internal/workload"
)

const purchaseRefusal = "this would buy a Mac reservation billed to the organization; buy one from the dashboard or with `daytona reservation create`, then call again"

func (e executor) checkValues(call apiRequest) error {
	switch call.op.ID {
	case "create_macos_sandbox":
		body, err := objectBody(call.body)
		if err != nil {
			return err
		}
		var reservation string
		if json.Unmarshal(body["reservation"], &reservation) != nil || reservation == "" || reservation == "new" {
			return &toolError{Code: "PURCHASE_REQUIRED", Message: purchaseRefusal}
		}
	case "update_reservation":
		body, err := objectBody(call.body)
		if err != nil {
			return err
		}
		for _, key := range []string{"auto_renew", "auto_renew_when_empty"} {
			var enabled bool
			if json.Unmarshal(body[key], &enabled) == nil && enabled {
				return &toolError{Code: "PURCHASE_REQUIRED", Message: purchaseRefusal}
			}
		}
	case "create_gpu_sandbox", "create_gpu_sandbox_from_snapshot":
		if e.deps.HTTPTransport() {
			return &toolError{Code: "UNSUPPORTED_OPERATION", Message: "GPU sandboxes are created from the dashboard, the CLI or an SDK, or through `daytona mcp` on your own machine"}
		}
	}
	return nil
}

// checkStart runs for every status the API starts a macOS sandbox from: it
// cold-boots a paused sandbox as well as a stopped one, and routes a stopping
// or pausing one once it settles. Each of those starts can buy a reservation.
func (e executor) checkStart(ctx context.Context, sandbox workload.ResolvedSandbox) error {
	if sandbox.Detail.Class != "macos" {
		return nil
	}
	switch sandbox.Detail.Status {
	case "stopped", "paused", "stopping", "pausing":
	default:
		return nil
	}
	op, exists := apiindex.Lookup("list_reservations")
	if !exists || !e.allowed(op) {
		return &toolError{Code: "PURCHASE_REQUIRED", Message: purchaseRefusal}
	}
	found, err := macguard.Available(ctx, sandbox.Detail.RegionId, func(ctx context.Context, cursor string) (macguard.Page, error) {
		call := apiRequest{op: op, client: sandbox.Client,
			params: parameters{path: op.Path, query: url.Values{"limit": {"200"}}}}
		if cursor != "" {
			call.params.query.Set("cursor", cursor)
		}
		return reservationPage(ctx, call)
	})
	if err != nil || !found {
		return &toolError{Code: "PURCHASE_REQUIRED", Message: purchaseRefusal}
	}
	return nil
}

func reservationPage(ctx context.Context, call apiRequest) (macguard.Page, error) {
	resp, err := call.send(ctx)
	if err != nil {
		return macguard.Page{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return macguard.Page{}, invalid("reservations could not be read")
	}
	// Decode only the fields that authorize a start; no untrusted recursion
	// enters the typed result, and the read is bounded independently of paging.
	data, err := io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
	if err != nil || len(data) > 8<<20 {
		return macguard.Page{}, invalid("reservations response exceeded the limit")
	}
	if err := checkJSONDepth(data); err != nil {
		return macguard.Page{}, err
	}
	var page struct {
		Reservations []struct {
			Region string `json:"region_id"`
			Status string `json:"status"`
		} `json:"reservations"`
		NextCursor string `json:"next_cursor"`
	}
	if err := json.Unmarshal(data, &page); err != nil {
		return macguard.Page{}, invalid("reservations response was invalid")
	}
	out := macguard.Page{NextCursor: page.NextCursor}
	for _, reservation := range page.Reservations {
		out.Reservations = append(out.Reservations, macguard.Reservation{Region: reservation.Region, Status: reservation.Status})
	}
	return out, nil
}
