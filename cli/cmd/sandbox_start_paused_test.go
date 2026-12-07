// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/cerr"
)

func TestSandboxStart_coldBoots_whenPaused(t *testing.T) {
	for _, class := range []string{"linux", "windows", "macos"} {
		t.Run(class, func(t *testing.T) {
			// Given
			id := testMacSandboxID
			requests := []expectedRequest{
				{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, class, "paused")},
			}
			if class == "macos" {
				requests = append(requests, macReservationsRead("region-b", "active"))
			}
			requests = append(requests,
				expectedRequest{method: http.MethodPost, path: "/sandboxes/" + id + "/start", status: 202, response: `{"status":"pending","id":"` + id + `"}`},
				expectedRequest{method: http.MethodGet, path: "/sandboxes/" + id, query: "wait=running&timeout_ms=55000", status: 200, response: sandboxDetailFixture(id, class, "running")},
			)
			if class == "macos" {
				requests = append(requests, expectedRequest{
					method: http.MethodGet, path: "/sandboxes/" + id, status: 200,
					response: strings.Replace(sandboxDetailFixture(id, class, "running"), `"status":"running"`, `"status":"running","mac_boot_mode":"cold","reservation_id":"region-b:reservation-new"`, 1),
					check: func(t *testing.T, r *http.Request, _ []byte) {
						assert.Empty(t, r.URL.RawQuery)
					},
				})
			}

			// When
			stdout, _, err := runCLI(t, []string{"sandbox", "start", id}, requests)

			// Then: the ordered HTTP expectations refuse /resume.
			require.NoError(t, err)
			detail := requireJSONStdout(t, stdout)
			require.Equal(t, "running", detail["status"])
			if class == "macos" {
				require.Equal(t, "cold", detail["mac_boot_mode"])
				require.Equal(t, "region-b:reservation-new", detail["reservation_id"])
			}
		})
	}
}

func TestSandboxStart_refusesMacPurchase_whenPausedWithoutConsent(t *testing.T) {
	// Given
	id := testMacSandboxID
	readDone := false
	reservations := macReservationsRead("region-b", "ending")
	reservations.check = func(*testing.T, *http.Request, []byte) { readDone = true }

	// When
	stdout, _, err := runCLI(t, []string{"sandbox", "start", id, "--no-wait"}, []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "macos", "paused")},
		reservations,
	})

	// Then
	require.True(t, readDone, "the reservations must be read before refusing the purchase")
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
	require.Empty(t, stdout)
}

func TestSandboxAction_keepsRunningResult_whenMacMetadataReadFails(t *testing.T) {
	for _, verb := range []string{"start", "resume"} {
		t.Run(verb, func(t *testing.T) {
			// Given
			id := testMacSandboxID
			requests := []expectedRequest{
				{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "macos", "paused")},
				{method: http.MethodPost, path: "/sandboxes/" + id + "/" + verb, status: 202, response: `{"status":"pending","id":"` + id + `"}`},
				{method: http.MethodGet, path: "/sandboxes/" + id, query: "wait=running&timeout_ms=55000", status: 200, response: sandboxDetailFixture(id, "macos", "running")},
				{method: http.MethodGet, path: "/sandboxes/" + id, status: 503, response: `{"code":"SERVICE_UNAVAILABLE","message":"metadata unavailable","source":"DAYTONA_API"}`, check: func(t *testing.T, r *http.Request, _ []byte) {
					assert.Empty(t, r.URL.RawQuery)
				}},
			}

			// When
			stdout, _, err := runCLI(t, []string{"sandbox", verb, id, "--yes"}, requests)

			// Then
			require.NoError(t, err)
			require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
		})
	}
}

func TestSandboxStart_acceptsMacPurchase_whenPausedWithYes(t *testing.T) {
	// Given
	id := testMacSandboxID
	requests := []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "macos", "paused")},
		{method: http.MethodPost, path: "/sandboxes/" + id + "/start", status: 202, response: `{"status":"pending","id":"` + id + `"}`},
		{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "macos", "pending")},
	}

	// When
	stdout, _, err := runCLI(t, []string{"sandbox", "start", id, "--no-wait", "--yes"}, requests)

	// Then: --yes skips the reservation read, not the cold-start request.
	require.NoError(t, err)
	require.Equal(t, "pending", requireJSONStdout(t, stdout)["status"])
}

func TestSandboxStart_surfacesAPIError_whenPausedColdBootIsForbidden(t *testing.T) {
	// Given
	id := testMacSandboxID
	posted := false
	requests := []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "linux", "paused")},
		{method: http.MethodPost, path: "/sandboxes/" + id + "/start", status: 403, response: `{"code":"FORBIDDEN","message":"start forbidden","source":"DAYTONA_API"}`, check: func(*testing.T, *http.Request, []byte) { posted = true }},
	}

	// When
	stdout, _, err := runCLI(t, []string{"sandbox", "start", id}, requests)

	// Then
	require.True(t, posted)
	require.Equal(t, cerr.ExitForbidden, cerr.ExitCode(err))
	require.Empty(t, stdout)
}

func TestSandboxResume_surfacesConflict_whenStopped(t *testing.T) {
	// Given
	id := testMacSandboxID
	posted := false
	requests := []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "linux", "stopped")},
		{method: http.MethodPost, path: "/sandboxes/" + id + "/resume", status: 409, response: `{"code":"CONFLICT","message":"sandbox is not paused","source":"DAYTONA_API"}`, check: func(*testing.T, *http.Request, []byte) { posted = true }},
	}

	// When
	stdout, _, err := runCLI(t, []string{"sandbox", "resume", id}, requests)

	// Then
	require.True(t, posted)
	require.Equal(t, cerr.ExitConflict, cerr.ExitCode(err))
	require.Empty(t, stdout)
}
