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
		var renew bool
		if json.Unmarshal(body["auto_renew"], &renew) == nil && renew {
			return &toolError{Code: "PURCHASE_REQUIRED", Message: purchaseRefusal}
		}
	case "create_gpu_sandbox", "create_gpu_sandbox_from_snapshot":
		if e.deps.HTTPTransport() {
			return &toolError{Code: "UNSUPPORTED_OPERATION", Message: "GPU sandboxes are created from the dashboard, the CLI or an SDK, or through `daytona mcp` on your own machine"}
		}
	}
	return nil
}

func (e executor) checkStart(ctx context.Context, sandbox workload.ResolvedSandbox) error {
	if sandbox.Detail.Class != "macos" || sandbox.Detail.Status != "stopped" {
		return nil
	}
	op, exists := apiindex.Lookup("list_reservations")
	if !exists || !e.allowed(op) {
		return &toolError{Code: "PURCHASE_REQUIRED", Message: purchaseRefusal}
	}
	seen := make(map[string]bool)
	cursor := ""
	for {
		call := apiRequest{op: op, client: sandbox.Client,
			params: parameters{path: op.Path, query: url.Values{"limit": {"200"}}}}
		if cursor != "" {
			call.params.query.Set("cursor", cursor)
		}
		found, next, err := reservationPage(ctx, call, sandbox.Detail.RegionId)
		if err != nil {
			return &toolError{Code: "PURCHASE_REQUIRED", Message: purchaseRefusal}
		}
		if found {
			return nil
		}
		if next == "" || seen[next] {
			return &toolError{Code: "PURCHASE_REQUIRED", Message: purchaseRefusal}
		}
		seen[next], cursor = true, next
	}
}

func reservationPage(ctx context.Context, call apiRequest, region string) (bool, string, error) {
	resp, err := call.send(ctx)
	if err != nil {
		return false, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, "", invalid("reservations could not be read")
	}
	// Decode only the fields that authorize a start; no untrusted recursion
	// enters the typed result, and the read is bounded independently of paging.
	data, err := io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
	if err != nil || len(data) > 8<<20 {
		return false, "", invalid("reservations response exceeded the limit")
	}
	if err := checkJSONDepth(data); err != nil {
		return false, "", err
	}
	var page struct {
		Reservations []struct {
			Region string `json:"region_id"`
			Status string `json:"status"`
		} `json:"reservations"`
		NextCursor string `json:"next_cursor"`
	}
	if err := json.Unmarshal(data, &page); err != nil {
		return false, "", invalid("reservations response was invalid")
	}
	for _, reservation := range page.Reservations {
		if reservation.Region != region {
			continue
		}
		switch reservation.Status {
		case "pending_charge", "pending_mac", "active":
			return true, "", nil
		}
	}
	return false, page.NextCursor, nil
}
