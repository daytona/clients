// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"testing"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

func TestSandboxStart_postsOnce_whenResolvedInAnyStatus(t *testing.T) {
	// The API represents starting with queued, pending, assigned and booting.
	for _, status := range []string{"paused", "stopped", "running", "queued", "pending", "assigned", "booting", "stopping", "pausing"} {
		t.Run(status, func(t *testing.T) {
			// Given
			id := testMacSandboxID
			requests := []expectedRequest{
				{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "linux", status)},
				{method: http.MethodPost, path: "/sandboxes/" + id + "/start", status: 202, response: `{"status":"pending","id":"` + id + `"}`},
				{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "linux", "pending")},
			}

			// When
			stdout, _, err := runCLI(t, []string{"sandbox", "start", id, "--no-wait"}, requests)

			// Then: resolution precedes one start, with only the existing detail read after acceptance.
			require.NoError(t, err)
			require.Equal(t, "pending", requireJSONStdout(t, stdout)["status"])
		})
	}
}

func TestSandboxStart_surfacesConflict_whenAPIRefusesResolvedStatus(t *testing.T) {
	for _, status := range []string{"running", "booting", "stopping", "pausing"} {
		t.Run(status, func(t *testing.T) {
			for _, code := range []string{"CONFLICT", "SANDBOX_TRANSITION_IN_PROGRESS"} {
				t.Run(code, func(t *testing.T) {
					// Given
					id := testMacSandboxID
					posted := false
					requests := []expectedRequest{
						{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "linux", status)},
						{method: http.MethodPost, path: "/sandboxes/" + id + "/start", status: 409, response: `{"code":"` + code + `","message":"start refused","source":"DAYTONA_API"}`, check: func(*testing.T, *http.Request, []byte) { posted = true }},
					}

					// When
					stdout, _, err := runCLI(t, []string{"sandbox", "start", id}, requests)

					// Then: no wait, retry, resume fallback or local success masks the API refusal.
					require.True(t, posted)
					require.Empty(t, stdout)
					require.Equal(t, cerr.ExitConflict, cerr.ExitCode(err))
					var refusal *api.APIError
					require.ErrorAs(t, err, &refusal)
					require.Equal(t, code, refusal.Code)
					require.Equal(t, http.StatusConflict, refusal.Status)
					require.Equal(t, "start refused", refusal.Message)
				})
			}
		})
	}
}

func TestSandboxStart_preservesAcceptedOperation_whenNoWaitDetailReadFails(t *testing.T) {
	// Given
	id := testMacSandboxID
	ack := `{"status":"pending","id":"` + id + `"}`
	requests := []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "linux", "running")},
		{method: http.MethodPost, path: "/sandboxes/" + id + "/start", status: 202, response: ack},
		{method: http.MethodGet, path: "/sandboxes/" + id, status: 403, response: `{"code":"FORBIDDEN","message":"read forbidden","source":"DAYTONA_API"}`},
	}

	// When
	stdout, _, err := runCLI(t, []string{"sandbox", "start", id, "--no-wait"}, requests)

	// Then
	require.NoError(t, err)
	require.JSONEq(t, ack, stdout)
}

func TestSandboxStart_waitsAfterAcceptance_whenAlreadyStarting(t *testing.T) {
	// Given
	id := testMacSandboxID
	requests := []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "linux", "booting")},
		{method: http.MethodPost, path: "/sandboxes/" + id + "/start", status: 202, response: `{"status":"pending","id":"` + id + `"}`},
		{method: http.MethodGet, path: "/sandboxes/" + id, query: "wait=running&timeout_ms=55000", status: 200, response: sandboxDetailFixture(id, "linux", "running")},
	}

	// When
	stdout, _, err := runCLI(t, []string{"sandbox", "start", id}, requests)

	// Then
	require.NoError(t, err)
	require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
}

func TestSandboxStart_requiresMacConsent_whenRunningOrStarting(t *testing.T) {
	for _, status := range []string{"running", "booting"} {
		t.Run(status, func(t *testing.T) {
			// Given
			id := testMacSandboxID
			readDone := false
			reservations := macReservationsRead("region-b", "ending")
			reservations.check = func(*testing.T, *http.Request, []byte) { readDone = true }

			// When
			stdout, _, err := runCLI(t, []string{"sandbox", "start", id, "--no-wait"}, []expectedRequest{
				{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: sandboxDetailFixture(id, "macos", status)},
				reservations,
			})

			// Then: consent still gates the start request, regardless of the resolved status.
			require.True(t, readDone)
			require.Empty(t, stdout)
			require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
		})
	}
}
