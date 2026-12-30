// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

const (
	regionReservationID = "7a1c2e34-5b6d-4e8f-9a0b-1c2d3e4f5a6b"
	// regionReservationID as base58 of its 16 bytes.
	regionReservationBase58 = "G5Zf6gkW57R4joecjLEyNJ"
)

// listedReservation is runtimeReservation listed with id in region.
func listedReservation(id, region string) string {
	item := strings.Replace(runtimeReservation, `"id":"res_fixture"`, `"id":"`+id+`"`, 1)
	item = strings.Replace(item, `"region_id":"earth"`, `"region_id":"`+region+`"`, 1)
	return strings.TrimSuffix(item, "}") + `,"cursor":"row-` + id + `"}`
}

// macRegionList is a region tree: two Mac Edges, a Linux-only Edge, an Edge
// that declares no classes, and their parents.
const macRegionList = `{"default_region_id":"earth","default_region_pinned":false,"regions":[
{"id":"earth","name":"Earth","available":true,"parent_region_ids":[]},
{"id":"eu","name":"Europe","available":true,"classes":["linux","macos"],"parent_region_ids":["earth"]},
{"id":"eu-fra-1","name":"Frankfurt","available":true,"classes":["macos"],"parent_region_ids":["earth","eu"]},
{"id":"eu-lin-1","name":"Linux","available":true,"classes":["linux"],"parent_region_ids":["earth","eu"]},
{"id":"us","name":"US","available":true,"parent_region_ids":["earth"]},
{"id":"us-ash-1","name":"Ashburn","available":true,"parent_region_ids":["earth","us"]}]}`

const reservationNotFound = `{"code":"NOT_FOUND","message":"not found","source":"DAYTONA_API"}`

// regionAPI lists pages in order, keyed by the cursor that reads them, and
// answers every other request as its operation succeeds. With owner set, a
// reservation request that names another region answers 404 (from eu-fra-1
// as the router answers a region it does not route), or 503 for every
// region when owner is "unavailable".
func regionAPI(t *testing.T, pages map[string]runtimeReply, owner ...string) *runtimeAPI {
	t.Helper()
	return newRuntimeAPI(t, func(r *http.Request, _ []byte) runtimeReply {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/reservations":
			return pages[r.URL.Query().Get("cursor")]
		case r.Method == http.MethodGet && r.URL.Path == "/regions":
			return runtimeReply{status: 200, body: macRegionList}
		case r.Method == http.MethodPost:
			return runtimeReply{status: 202, body: runtimeCreated}
		case len(owner) == 1 && owner[0] == "unavailable" && r.Header.Get("X-Daytona-Region") != "":
			return runtimeReply{status: 503, body: `{"code":"SERVICE_UNAVAILABLE","message":"try again","source":"DAYTONA_API"}`}
		case len(owner) == 1 && r.Header.Get("X-Daytona-Region") == "eu-fra-1" && owner[0] != "eu-fra-1":
			// As the router answers a region it does not route.
			return runtimeReply{status: 404, body: `{"code":"NOT_FOUND","message":"region \"eu-fra-1\" does not exist","source":"ROUTER"}`}
		case len(owner) == 1 && r.Header.Get("X-Daytona-Region") != "" && r.Header.Get("X-Daytona-Region") != owner[0]:
			return runtimeReply{status: 404, body: reservationNotFound}
		default:
			return runtimeReply{status: 200, body: runtimeReservation}
		}
	})
}

func oneListedPage(region string) map[string]runtimeReply {
	return map[string]runtimeReply{"": {status: 200,
		body: `{"reservations":[` + listedReservation(regionReservationID, region) + `]}`}}
}

type reservationCall struct {
	name   string
	tool   string
	method string
	path   string
	args   func(reference string) map[string]any
}

var reservationCalls = []reservationCall{
	{"get", "daytona_api_read", http.MethodGet, "/reservations/", func(reference string) map[string]any {
		return map[string]any{"operation": "get_reservation", "path_params": map[string]string{"id": reference}}
	}},
	{"update", "daytona_api_write", http.MethodPatch, "/reservations/", func(reference string) map[string]any {
		return map[string]any{"operation": "update_reservation", "path_params": map[string]string{"id": reference},
			"body": map[string]bool{"auto_renew": false}}
	}},
	{"create", "daytona_api_write", http.MethodPost, "/sandboxes/macos", func(reference string) map[string]any {
		return map[string]any{"operation": "create_macos_sandbox",
			"body": map[string]any{"image": "base-macos", "reservation": reference}}
	}},
}

// The call itself: the last request to its route, after any lookup reads.
func reservationTarget(t *testing.T, requests []runtimeRequest, call reservationCall) runtimeRequest {
	t.Helper()
	var targets []runtimeRequest
	for _, request := range requests {
		if request.request.Method == call.method && strings.HasPrefix(request.request.URL.Path, call.path) &&
			request.request.URL.Path != "/reservations" {
			targets = append(targets, request)
		}
	}
	require.NotEmpty(t, targets)
	return targets[len(targets)-1]
}

// The regions that reservation reads named, in order.
func readRegions(requests []runtimeRequest) []string {
	var out []string
	for _, request := range requests {
		if request.request.Method == http.MethodGet && strings.HasPrefix(request.request.URL.Path, "/reservations/") {
			out = append(out, request.request.Header.Get("X-Daytona-Region"))
		}
	}
	return out
}

func regionReads(requests []runtimeRequest) int {
	reads := 0
	for _, request := range requests {
		if request.request.URL.Path == "/regions" {
			reads++
		}
	}
	return reads
}

func listReads(requests []runtimeRequest) int {
	reads := 0
	for _, request := range requests {
		if request.request.Method == http.MethodGet && request.request.URL.Path == "/reservations" {
			reads++
		}
	}
	return reads
}

func TestHostedReservationCallsNameTheListedRegion(t *testing.T) {
	for _, call := range reservationCalls {
		for _, reference := range []string{regionReservationID, strings.ToUpper(regionReservationID),
			"{" + regionReservationID + "}", regionReservationBase58, "sbx_" + regionReservationBase58} {
			t.Run(call.name+"/"+reference, func(t *testing.T) {
				// Given
				upstream := regionAPI(t, oneListedPage("eu-fra-1"))
				session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true, hosted: true})
				// When
				result := runtimeCall(t, session, &mcp.CallToolParams{Name: call.tool, Arguments: call.args(reference)})
				// Then
				require.False(t, result.IsError)
				requests := upstream.requests()
				require.Equal(t, 1, listReads(requests))
				require.Equal(t, "eu-fra-1", reservationTarget(t, requests, call).request.Header.Get("X-Daytona-Region"))
			})
		}
	}
}

func TestHostedReservationLookupReadsLaterPages(t *testing.T) {
	// Given
	upstream := regionAPI(t, map[string]runtimeReply{
		"":         {status: 200, body: `{"reservations":[` + listedReservation("00000000-0000-4000-8000-0000000000aa", "earth") + `],"next_cursor":"page-two"}`},
		"page-two": {status: 200, body: `{"reservations":[` + listedReservation(regionReservationID, "eu-fra-1") + `]}`},
	})
	session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", hosted: true})
	call := reservationCalls[0]
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: call.tool, Arguments: call.args(regionReservationID)})
	// Then
	require.False(t, result.IsError)
	requests := upstream.requests()
	require.Equal(t, 2, listReads(requests))
	require.Equal(t, "page-two", requests[1].request.URL.Query().Get("cursor"))
	require.Equal(t, "eu-fra-1", reservationTarget(t, requests, call).request.Header.Get("X-Daytona-Region"))
}

func TestReservationCallsThatNeedNoLookupSendNoRegion(t *testing.T) {
	for _, tc := range []struct {
		name      string
		hosted    bool
		reference string
		args      func(reservationCall, string) map[string]any
	}{
		// The local server's requests carry no relay signature, so the router searches.
		{name: "local", reference: regionReservationID},
		// A tagged ID routes by its tag.
		{name: "tagged", hosted: true, reference: regionReservationBase58 + "-eu-fra-1"},
		// No ID: the API answers as before.
		{name: "not_an_id", hosted: true, reference: "res_fixture"},
	} {
		for _, call := range reservationCalls {
			t.Run(tc.name+"/"+call.name, func(t *testing.T) {
				// Given
				upstream := regionAPI(t, oneListedPage("eu-fra-1"))
				session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true, hosted: tc.hosted})
				// When
				result := runtimeCall(t, session, &mcp.CallToolParams{Name: call.tool, Arguments: call.args(tc.reference)})
				// Then
				require.False(t, result.IsError)
				requests := upstream.requests()
				require.Zero(t, listReads(requests))
				require.Empty(t, reservationTarget(t, requests, call).request.Header.Values("X-Daytona-Region"))
			})
		}
	}
}

func TestHostedMacCreateKeepsItsNamedRegion(t *testing.T) {
	// Given
	upstream := regionAPI(t, oneListedPage("eu-fra-1"))
	session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true, hosted: true})
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
		Arguments: map[string]any{"operation": "create_macos_sandbox",
			"body": map[string]any{"image": "base-macos", "reservation": regionReservationID, "region_id": "earth"}}})
	// Then
	require.False(t, result.IsError)
	requests := upstream.requests()
	require.Zero(t, listReads(requests))
	target := reservationTarget(t, requests, reservationCalls[2])
	require.Empty(t, target.request.Header.Values("X-Daytona-Region"))
	body := runtimeDecode[map[string]json.RawMessage](t, json.RawMessage(target.body))
	require.JSONEq(t, `"earth"`, string(body["region_id"]))
}

func TestHostedReservationLookupWithoutAMatchSendsNoRegion(t *testing.T) {
	for _, tc := range []struct {
		name      string
		pages     map[string]runtimeReply
		note      bool
		probes    bool
		failProbe bool
	}{
		{name: "unlisted", probes: true, pages: map[string]runtimeReply{"": {status: 200, body: `{"reservations":[]}`}}},
		{name: "cursor_cycle", probes: true, pages: map[string]runtimeReply{
			"":         {status: 200, body: `{"reservations":[],"next_cursor":"page-two"}`},
			"page-two": {status: 200, body: `{"reservations":[],"next_cursor":"page-two"}`},
		}},
		{name: "probe_failure", note: true, failProbe: true, pages: map[string]runtimeReply{"": {status: 200, body: `{"reservations":[]}`}}},
		{name: "read_failure", note: true, pages: map[string]runtimeReply{
			"": {status: 503, body: `{"code":"SERVICE_UNAVAILABLE","message":"try again","source":"DAYTONA_API"}`},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			// No region holds it, so only the unrouted read answers.
			owner := "nowhere"
			if tc.failProbe {
				owner = "unavailable"
			}
			upstream := regionAPI(t, tc.pages, owner)
			session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", hosted: true})
			call := reservationCalls[0]
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: call.tool, Arguments: call.args(regionReservationID)})
			// Then
			require.False(t, result.IsError)
			requests := upstream.requests()
			switch {
			case tc.failProbe:
				require.Equal(t, []string{"eu-fra-1", ""}, readRegions(requests))
			case tc.probes:
				require.Equal(t, []string{"eu-fra-1", "us-ash-1", ""}, readRegions(requests))
			default:
				require.Equal(t, []string{""}, readRegions(requests))
			}
			require.Empty(t, reservationTarget(t, requests, call).request.Header.Values("X-Daytona-Region"))
			response := runtimeDecode[Response](t, result.StructuredContent)
			if tc.note {
				require.Contains(t, response.Notes, "the reservation's region could not be read, so the request went to the default Mac region")
			} else {
				require.Empty(t, response.Notes)
			}
		})
	}
}

// The list leaves out a reservation that ended more than 30 days ago, or every
// reservation of a cell that missed the router's fan-out while the list still
// answers 200: each call finds it in the Mac Edge that answers.
func TestHostedReservationLookupProbesUnlistedReservations(t *testing.T) {
	for _, tc := range []struct {
		call   reservationCall
		reads  []string
		region string
	}{
		{reservationCalls[0], []string{"eu-fra-1", "us-ash-1", "us-ash-1"}, "us-ash-1"},
		{reservationCalls[1], []string{"eu-fra-1", "us-ash-1"}, "us-ash-1"},
		{reservationCalls[2], []string{"eu-fra-1", "us-ash-1"}, "us-ash-1"},
	} {
		t.Run(tc.call.name, func(t *testing.T) {
			// Given
			upstream := regionAPI(t, map[string]runtimeReply{"": {status: 200, body: `{"reservations":[]}`,
				headers: http.Header{"X-Daytona-Cells-Failed": {"us-ash"}}}}, "us-ash-1")
			session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true, hosted: true})
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: tc.call.tool, Arguments: tc.call.args(regionReservationBase58)})
			// Then
			require.False(t, result.IsError)
			requests := upstream.requests()
			require.Equal(t, tc.reads, readRegions(requests))
			require.Equal(t, 1, regionReads(requests))
			require.Equal(t, tc.region, reservationTarget(t, requests, tc.call).request.Header.Get("X-Daytona-Region"))
		})
	}
}

// A failed lookup notes it on the call's error too: the default Mac region
// answers 404 for a reservation it does not hold.
func TestHostedReservationLookupFailureIsNotedOnAnError(t *testing.T) {
	for _, call := range reservationCalls {
		t.Run(call.name, func(t *testing.T) {
			// Given
			upstream := newRuntimeAPI(t, func(r *http.Request, _ []byte) runtimeReply {
				if r.URL.Path == "/reservations" {
					return runtimeReply{status: 503, body: `{"code":"SERVICE_UNAVAILABLE","message":"try again","source":"DAYTONA_API"}`}
				}
				return runtimeReply{status: 404, body: reservationNotFound}
			})
			session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true, hosted: true})
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: call.tool, Arguments: call.args(regionReservationID)})
			// Then
			require.Contains(t, runtimeError(t, result, "NOT_FOUND"), unroutedReservation)
		})
	}
}
