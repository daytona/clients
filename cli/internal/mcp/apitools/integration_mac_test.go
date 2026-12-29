// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestRuntimeMacCreateRequiresExistingReservationBeforeDependencies(t *testing.T) {
	for _, body := range []string{
		`{"image":"base-macos"}`,
		`{"image":"base-macos","reservation":""}`,
		`{"image":"base-macos","reservation":"new"}`,
	} {
		t.Run(body, func(t *testing.T) {
			// Given
			deps := &runtimeDeps{kind: "api_key", writes: true}
			session := runtimeSession(t, deps)
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
				Arguments: map[string]any{"operation": "create_macos_sandbox", "body": json.RawMessage(body)}})
			// Then
			require.Contains(t, runtimeError(t, result, "PURCHASE_REQUIRED"), "daytona reservation create")
			require.Zero(t, deps.apiCalls.Load())
			require.Zero(t, deps.resolveCalls.Load())
			require.Zero(t, deps.limitCalls.Load())
		})
	}
}

func TestRuntimeMacCreateUsesNamedReservationWithCleanupDefaults(t *testing.T) {
	// Given
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		return runtimeReply{status: 202, body: runtimeCreated}
	})
	session := runtimeSession(t, &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true})
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
		Arguments: map[string]any{"operation": "create_macos_sandbox",
			"body": map[string]any{"image": "base-macos", "reservation": "res_fixture"}}})
	// Then
	require.False(t, result.IsError)
	requests := upstream.requests()
	require.Len(t, requests, 1)
	body := runtimeDecode[map[string]json.RawMessage](t, json.RawMessage(requests[0].body))
	require.JSONEq(t, `"res_fixture"`, string(body["reservation"]))
	require.JSONEq(t, `{"timeout_seconds":14400,"on_timeout":"delete","idle_expiry_seconds":1800,"on_idle_timeout":"delete"}`,
		string(body["lifecycle_policy"]))
}

func TestRuntimeMacPurchaseLookupRequiresTheOriginalKey(t *testing.T) {
	// Given
	deps := &runtimeDeps{kind: "api_key"}
	session := runtimeSession(t, deps)
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_read",
		Arguments: map[string]any{"operation": "get_reservation_purchase", "query_params": map[string]bool{"bulk": false}}})
	// Then
	require.Contains(t, runtimeError(t, result, "UNSUPPORTED_OPERATION"), "Idempotency-Key")
	require.Zero(t, deps.apiCalls.Load())
}

func TestRuntimeMacReservationAutoRenewRequiresPurchaseConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		field   string
		enabled bool
	}{
		{"disable", "auto_renew", false},
		{"enable", "auto_renew", true},
		{"disable_when_empty", "auto_renew_when_empty", false},
		{"enable_when_empty", "auto_renew_when_empty", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
				return runtimeReply{status: 200, body: runtimeReservation}
			})
			deps := &runtimeDeps{home: upstream.client(), kind: "api_key", writes: true}
			session := runtimeSession(t, deps)
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
				Arguments: map[string]any{"operation": "update_reservation",
					"path_params": map[string]string{"id": "res_fixture"},
					"body":        map[string]bool{tc.field: tc.enabled}}})
			// Then
			if tc.enabled {
				require.Contains(t, runtimeError(t, result, "PURCHASE_REQUIRED"), "daytona reservation create")
				require.Empty(t, upstream.requests())
				require.Zero(t, deps.apiCalls.Load())
			} else {
				require.False(t, result.IsError)
				requests := upstream.requests()
				require.Len(t, requests, 1)
				require.JSONEq(t, `{"`+tc.field+`":false}`, string(requests[0].body))
			}
		})
	}
}

func TestRuntimeStoppedMacStartRequiresLiveRegionalReservation(t *testing.T) {
	for _, tc := range []struct {
		name, status, region string
		allowed, paginated   bool
		failure              bool
	}{
		{name: "active", status: "active", region: "earth", allowed: true},
		{name: "pending_charge", status: "pending_charge", region: "earth", allowed: true},
		{name: "pending_mac", status: "pending_mac", region: "earth", allowed: true},
		{name: "none"},
		{name: "other_region", status: "active", region: "moon"},
		{name: "ended", status: "ended", region: "earth"},
		{name: "failed_reservation", status: "failed", region: "earth"},
		{name: "read_failure", failure: true},
		{name: "second_page", status: "active", region: "earth", allowed: true, paginated: true},
		{name: "cursor_cycle", paginated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			upstream := newRuntimeAPI(t, func(r *http.Request, _ []byte) runtimeReply {
				if r.Method == http.MethodPost {
					return runtimeReply{status: 202, body: runtimeAccepted}
				}
				if tc.failure {
					return runtimeReply{status: 403, body: `{"code":"FORBIDDEN","message":"read denied","source":"DAYTONA_API"}`}
				}
				if tc.paginated && (r.URL.Query().Get("cursor") == "" || tc.status == "") {
					return runtimeReply{status: 200, body: `{"reservations":[],"next_cursor":"page-two"}`}
				}
				if tc.status == "" {
					return runtimeReply{status: 200, body: `{"reservations":[]}`}
				}
				reservation := strings.Replace(runtimeReservation, `"status":"active"`, `"status":"`+tc.status+`"`, 1)
				reservation = strings.Replace(reservation, `"region_id":"earth"`, `"region_id":"`+tc.region+`"`, 1)
				item := strings.TrimSuffix(reservation, "}") + `,"cursor":"row-cursor"}`
				return runtimeReply{status: 200, body: `{"reservations":[` + item + `]}`}
			})
			deps := &runtimeDeps{regional: upstream.client(), kind: "api_key", writes: true,
				detail: gen.Sandbox{Class: "macos", Status: "stopped", RegionId: "earth"}}
			session := runtimeSession(t, deps)
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
				Arguments: map[string]any{"operation": "start_sandbox",
					"path_params": map[string]string{"sandbox_id": "sbx_fixture"}}})
			// Then
			require.Equal(t, !tc.allowed, result.IsError)
			if !tc.allowed {
				require.Contains(t, runtimeError(t, result, "PURCHASE_REQUIRED"), "daytona reservation create")
			}
			requests := upstream.requests()
			posts := 0
			for _, request := range requests {
				if request.request.Method == http.MethodPost {
					posts++
					require.Equal(t, "/sandboxes/sbx_fixture/start", request.request.URL.Path)
				}
			}
			require.Equal(t, map[bool]int{false: 0, true: 1}[tc.allowed], posts)
			if tc.paginated {
				require.GreaterOrEqual(t, len(requests), 2)
				require.Equal(t, "page-two", requests[1].request.URL.Query().Get("cursor"))
			}
			require.Zero(t, deps.apiCalls.Load())
			require.Equal(t, int64(1), deps.resolveCalls.Load())
		})
	}
}

func TestRuntimePausedMacStartRequiresLiveRegionalReservation(t *testing.T) {
	for _, status := range []string{"paused", "pausing", "stopping"} {
		for _, live := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/live=%t", status, live), func(t *testing.T) {
				// Given
				upstream := newRuntimeAPI(t, func(r *http.Request, _ []byte) runtimeReply {
					if r.Method == http.MethodPost {
						return runtimeReply{status: 202, body: runtimeAccepted}
					}
					if !live {
						return runtimeReply{status: 200, body: `{"reservations":[]}`}
					}
					item := strings.TrimSuffix(runtimeReservation, "}") + `,"cursor":"row-cursor"}`
					return runtimeReply{status: 200, body: `{"reservations":[` + item + `]}`}
				})
				deps := &runtimeDeps{regional: upstream.client(), kind: "api_key", writes: true,
					detail: gen.Sandbox{Class: "macos", Status: status, RegionId: "earth"}}
				session := runtimeSession(t, deps)
				// When
				result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
					Arguments: map[string]any{"operation": "start_sandbox",
						"path_params": map[string]string{"sandbox_id": "sbx_fixture"}}})
				// Then
				requests := upstream.requests()
				require.NotEmpty(t, requests)
				require.Equal(t, http.MethodGet, requests[0].request.Method)
				require.Equal(t, "/reservations", requests[0].request.URL.Path)
				if live {
					require.False(t, result.IsError)
					require.Len(t, requests, 2)
					require.Equal(t, http.MethodPost, requests[1].request.Method)
					require.Equal(t, "/sandboxes/sbx_fixture/start", requests[1].request.URL.Path)
				} else {
					require.Contains(t, runtimeError(t, result, "PURCHASE_REQUIRED"), "daytona reservation create")
					require.Len(t, requests, 1)
				}
				require.Zero(t, deps.apiCalls.Load())
			})
		}
	}
}

func TestRuntimeStartThatCannotBootAMacDoesNotReadReservations(t *testing.T) {
	for _, detail := range []gen.Sandbox{
		{Class: "linux", Status: "paused", RegionId: "earth"},
		{Class: "macos", Status: "running", RegionId: "earth"},
	} {
		t.Run(string(detail.Class)+"/"+detail.Status, func(t *testing.T) {
			// Given
			upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
				return runtimeReply{status: 202, body: runtimeAccepted}
			})
			session := runtimeSession(t, &runtimeDeps{regional: upstream.client(), kind: "api_key", writes: true,
				detail: detail})
			// When
			result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
				Arguments: map[string]any{"operation": "start_sandbox",
					"path_params": map[string]string{"sandbox_id": "sbx_fixture"}}})
			// Then
			require.False(t, result.IsError)
			requests := upstream.requests()
			require.Len(t, requests, 1)
			require.Equal(t, "/sandboxes/sbx_fixture/start", requests[0].request.URL.Path)
		})
	}
}

func TestRuntimePausedMacResumeDoesNotReadReservations(t *testing.T) {
	// Given
	upstream := newRuntimeAPI(t, func(*http.Request, []byte) runtimeReply {
		return runtimeReply{status: 202, body: runtimeAccepted}
	})
	session := runtimeSession(t, &runtimeDeps{regional: upstream.client(), kind: "api_key", writes: true,
		detail: gen.Sandbox{Class: "macos", Status: "paused", RegionId: "earth"}})
	// When
	result := runtimeCall(t, session, &mcp.CallToolParams{Name: "daytona_api_write",
		Arguments: map[string]any{"operation": "resume_sandbox",
			"path_params": map[string]string{"sandbox_id": "sbx_fixture"}}})
	// Then
	require.False(t, result.IsError)
	requests := upstream.requests()
	require.Len(t, requests, 1)
	require.Equal(t, "/sandboxes/sbx_fixture/resume", requests[0].request.URL.Path)
}
