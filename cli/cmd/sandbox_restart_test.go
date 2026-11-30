// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"testing"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const restartID = "11111111-1111-1111-1111-111111111111"

// plainRead checks a read holds nothing: a long poll for running would be
// answered by the running a restart begins in.
func plainRead(t *testing.T, r *http.Request, _ []byte) {
	// check runs on the handler goroutine: assert, never require.
	assert.Empty(t, r.URL.RawQuery)
}

func restartRead(status string) expectedRequest {
	return expectedRequest{method: http.MethodGet, path: "/sandboxes/" + restartID, status: 200, response: sandboxDetailFixture(restartID, "linux", status), check: plainRead}
}

func restartAccepted() expectedRequest {
	return expectedRequest{method: http.MethodPost, path: "/sandboxes/" + restartID + "/restart", status: 202, response: `{"status":"stopping","id":"` + restartID + `"}`}
}

func TestSandboxRestart_waitsPastTheRunningItBeginsIn(t *testing.T) {
	stdout, _, err := runCLI(t, []string{"sandbox", "restart", restartID}, []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + restartID, status: 200, response: sandboxDetailFixture(restartID, "linux", "running")},
		restartAccepted(),
		restartRead("running"),
		restartRead("stopping"),
		{method: http.MethodGet, path: "/sandboxes/" + restartID, query: "wait=running&timeout_ms=55000", status: 200, response: sandboxDetailFixture(restartID, "linux", "stopped")},
		{method: http.MethodGet, path: "/sandboxes/" + restartID, query: "wait=running&timeout_ms=55000", status: 200, response: sandboxDetailFixture(restartID, "linux", "booting")},
		{method: http.MethodGet, path: "/sandboxes/" + restartID, status: 200, response: sandboxDetailFixture(restartID, "linux", "running"), check: func(t *testing.T, r *http.Request, _ []byte) {
			assert.Equal(t, "running", r.URL.Query().Get("wait"))
			assert.NotEmpty(t, r.URL.Query().Get("timeout_ms"))
		}},
	})
	require.NoError(t, err)
	require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
}

func TestSandboxRestart_stoppedAfterTheStartBeganIsAConflict(t *testing.T) {
	_, _, err := runCLI(t, []string{"sandbox", "restart", restartID}, []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + restartID, status: 200, response: sandboxDetailFixture(restartID, "linux", "running")},
		restartAccepted(),
		restartRead("assigned"),
		{method: http.MethodGet, path: "/sandboxes/" + restartID, query: "wait=running&timeout_ms=55000", status: 200, response: sandboxDetailFixture(restartID, "linux", "stopped")},
	})
	require.Error(t, err)
	require.Equal(t, cerr.ExitConflict, cerr.ExitCode(err))
	require.ErrorContains(t, err, "sandbox "+restartID+" reached stopped, not running")
}

func TestSandboxRestart_pausedAfterTheStartBeganIsAConflict(t *testing.T) {
	_, _, err := runCLI(t, []string{"sandbox", "restart", restartID}, []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + restartID, status: 200, response: sandboxDetailFixture(restartID, "linux", "running")},
		restartAccepted(),
		restartRead("booting"),
		{method: http.MethodGet, path: "/sandboxes/" + restartID, query: "wait=running&timeout_ms=55000", status: 200, response: sandboxDetailFixture(restartID, "linux", "paused")},
	})
	require.Error(t, err)
	require.Equal(t, cerr.ExitConflict, cerr.ExitCode(err))
	require.ErrorContains(t, err, "sandbox "+restartID+" reached paused, not running")
}

func TestSandboxRestart_neverLeavingRunningTimesOut(t *testing.T) {
	expected := []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + restartID, status: 200, response: sandboxDetailFixture(restartID, "linux", "running")},
		restartAccepted(),
	}
	for range 3 {
		expected = append(expected, restartRead("running"))
	}
	_, _, err := runCLI(t, []string{"sandbox", "restart", restartID, "--timeout", "500ms"}, expected)
	require.Error(t, err)
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
}

// A start the platform refuses after the stop leaves the sandbox stopped
// without any start state: that is no conflict, and the wait runs out.
func TestSandboxRestart_stoppedWithoutAStartTimesOut(t *testing.T) {
	expected := []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + restartID, status: 200, response: sandboxDetailFixture(restartID, "linux", "running")},
		restartAccepted(),
		restartRead("stopping"),
	}
	for range 2 {
		expected = append(expected, expectedRequest{method: http.MethodGet, path: "/sandboxes/" + restartID, status: 200, response: sandboxDetailFixture(restartID, "linux", "stopped")})
	}
	_, _, err := runCLI(t, []string{"sandbox", "restart", restartID, "--timeout", "500ms"}, expected)
	require.Error(t, err)
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
}

func TestSandboxRestart_noWait(t *testing.T) {
	stdout, _, err := runCLI(t, []string{"sandbox", "restart", restartID, "--no-wait"}, []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + restartID, status: 200, response: sandboxDetailFixture(restartID, "linux", "running")},
		restartAccepted(),
		{method: http.MethodGet, path: "/sandboxes/" + restartID, status: 200, response: sandboxDetailFixture(restartID, "linux", "stopping")},
	})
	require.NoError(t, err)
	require.JSONEq(t, sandboxDetailFixture(restartID, "linux", "stopping"), stdout)
}

func TestSandboxRestart_refusalsExitWithConflict(t *testing.T) {
	for _, code := range []string{"NOT_SUPPORTED_FOR_CLASS", "CONFLICT"} {
		t.Run(code, func(t *testing.T) {
			_, _, err := runCLI(t, []string{"sandbox", "restart", restartID}, []expectedRequest{
				{method: http.MethodGet, path: "/sandboxes/" + restartID, status: 200, response: sandboxDetailFixture(restartID, "linux", "running")},
				{method: http.MethodPost, path: "/sandboxes/" + restartID + "/restart", status: 409, response: `{"code":"` + code + `","message":"refused","source":"DAYTONA_API"}`},
			})
			require.Error(t, err)
			require.Equal(t, cerr.ExitConflict, cerr.ExitCode(err))
		})
	}
}
