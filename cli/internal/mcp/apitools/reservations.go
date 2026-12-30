// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/mcp/macguard"
	"github.com/daytona/clients/cli/internal/mcp/sandboxtoken"
	"github.com/daytona/clients/cli/internal/regions"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/google/uuid"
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
	found, err := macguard.Available(ctx, sandbox.Detail.RegionId, reservationPages(op, sandbox.Client))
	if err != nil || !found {
		return &toolError{Code: "PURCHASE_REQUIRED", Message: purchaseRefusal}
	}
	return nil
}

// reservationPages reads the list one page at a time with client.
func reservationPages(op apiindex.Operation, client *api.Client) func(context.Context, string) (macguard.Page, error) {
	return func(ctx context.Context, cursor string) (macguard.Page, error) {
		call := apiRequest{op: op, client: client,
			params: parameters{path: op.Path, query: url.Values{"limit": {"200"}}}}
		if cursor != "" {
			call.params.query.Set("cursor", cursor)
		}
		return reservationPage(ctx, call)
	}
}

// routeReservation names the region of the reservation that a hosted call
// reads, changes or creates a macOS sandbox on. The edge router finds the
// owning cell of an untagged reservation ID by reading it in every cell, but
// not for a relayed request, whose signature covers only its own method and
// path. This MCP server's own signed list names the region instead, sent as
// x-daytona-region, which the signature does not cover; a reservation the
// list leaves out is read in each Mac region. A tagged ID routes by its tag,
// and a create that names region_id keeps it.
func (e executor) routeReservation(ctx context.Context, call *apiRequest, in executionInput) error {
	if !e.deps.HTTPTransport() {
		return nil
	}
	var reference string
	switch call.op.ID {
	case "get_reservation", "update_reservation":
		id, _, err := scalar(in.PathParams["id"])
		if err != nil {
			return err
		}
		reference = id
	case "create_macos_sandbox":
		body, err := objectBody(call.body)
		if err != nil {
			return err
		}
		var region string
		if json.Unmarshal(body["region_id"], &region) == nil && region != "" {
			return nil
		}
		// checkValues already required a named reservation.
		if json.Unmarshal(body["reservation"], &reference) != nil {
			return nil
		}
	default:
		return nil
	}
	id, ok := reservationUUID(reference)
	if !ok {
		return nil
	}
	op, exists := apiindex.Lookup("list_reservations")
	if !exists || !e.allowed(op) {
		return nil
	}
	region, err := macguard.RegionOf(ctx, id, reservationPages(op, call.client))
	// The list leaves out reservations that ended more than 30 days ago,
	// which can still be read and changed. A create needs a live one.
	if err == nil && region == "" && call.op.ID != "create_macos_sandbox" {
		region, err = e.probeReservation(ctx, call.client, reference)
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		call.notes = append(call.notes, "the reservation's region could not be read, so the request went to the default Mac region")
		return nil
	}
	call.region = region
	return nil
}

// maxReservationProbes bounds the regions probeReservation reads in.
const maxReservationProbes = 16

// probeReservation finds an unlisted reservation by reading it in each leaf
// region that can run macOS, with its own signed request per region. "" when
// every region answers 404 or 400; any other answer fails the lookup.
func (e executor) probeReservation(ctx context.Context, client *api.Client, reference string) (string, error) {
	regionsOp, listed := apiindex.Lookup("list_regions")
	readOp, readable := apiindex.Lookup("get_reservation")
	if !listed || !readable || !e.allowed(regionsOp) || !e.allowed(readOp) {
		return "", nil
	}
	candidates, err := macRegions(ctx, apiRequest{op: regionsOp, client: client, params: parameters{path: regionsOp.Path}})
	if err != nil {
		return "", err
	}
	path := strings.Replace(readOp.Path, "{id}", url.PathEscape(reference), 1)
	for _, region := range candidates {
		probe := apiRequest{op: readOp, client: client, params: parameters{path: path}, region: region}
		resp, err := probe.send(ctx)
		if err != nil {
			return "", err
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusOK:
			return region, nil
		// Not in this region, or a region the router does not route.
		case http.StatusNotFound, http.StatusBadRequest:
		default:
			return "", invalid("the reservation could not be read in " + region)
		}
	}
	return "", nil
}

// macRegions lists the leaf regions that declare macOS, or declare no
// classes, at most maxReservationProbes of them.
func macRegions(ctx context.Context, call apiRequest) ([]string, error) {
	resp, err := call.send(ctx)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, invalid("regions could not be read")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return nil, invalid("regions response exceeded the limit")
	}
	if err := checkJSONDepth(data); err != nil {
		return nil, err
	}
	var listing struct {
		Regions []struct {
			ID      string   `json:"id"`
			Classes []string `json:"classes"`
			Parents []string `json:"parent_region_ids"`
		} `json:"regions"`
	}
	if err := json.Unmarshal(data, &listing); err != nil {
		return nil, invalid("regions response was invalid")
	}
	parents := make(map[string]bool)
	for _, region := range listing.Regions {
		for _, parent := range region.Parents {
			parents[parent] = true
		}
	}
	var out []string
	for _, region := range listing.Regions {
		if region.ID == "" || parents[region.ID] || (region.Classes != nil && !slices.Contains(region.Classes, "macos")) {
			continue
		}
		if out = append(out, region.ID); len(out) == maxReservationProbes {
			break
		}
	}
	return out, nil
}

// reservationUUID is the canonical UUID of an untagged reservation ID, as the
// API decodes it: a UUID, or base58 of its 16 bytes. A region-tagged ID, or a
// value that is no ID, has none.
func reservationUUID(reference string) (string, bool) {
	if parsed, err := uuid.Parse(reference); err == nil {
		return parsed.String(), true
	}
	if !regions.IsSandboxID(reference) || regions.TagOf(reference) != "" {
		return "", false
	}
	return sandboxtoken.SandboxUUID(reference)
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
			ID     string `json:"id"`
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
		out.Reservations = append(out.Reservations, macguard.Reservation{ID: reservation.ID, Region: reservation.Region, Status: reservation.Status})
	}
	return out, nil
}
