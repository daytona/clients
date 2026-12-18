// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/cerr"
)

const (
	exitActionID  = "0123456789abcdef0123456789abcdef"
	exitActionURL = "/sandboxes/" + settingsSandboxID + "/process-exit-action"
	armedExitBody = `{"id":"` + exitActionID + `","pid":4242,"action":"delete","delay_seconds":30,"status":"armed","created_at":"2026-12-18T08:00:00Z"}`
	unsetExitBody = `{"id":null,"pid":null,"action":null,"delay_seconds":null,"status":"unset","created_at":null}`
)

func sandboxDetailRequest() expectedRequest {
	return expectedRequest{method: http.MethodGet, path: "/sandboxes/" + settingsSandboxID, status: 200, response: sandboxDetailFixture(settingsSandboxID, "linux", "running")}
}

func TestSandboxExitActionCreateSendsTheProcessAndAction(t *testing.T) {
	stdout, _, err := runCLI(t, []string{"sandbox", "exit-action", "create", settingsSandboxID, "--pid", "4242", "--action", "delete", "--delay", "30s"}, []expectedRequest{
		sandboxDetailRequest(),
		{method: http.MethodPost, path: exitActionURL, status: 201, bodyJSON: `{"pid":4242,"action":"delete","delay_seconds":30}`, response: armedExitBody},
	})
	require.NoError(t, err)
	out := requireJSONStdout(t, stdout)
	require.Equal(t, exitActionID, out["id"])
	require.Equal(t, "armed", out["status"])
}

func TestSandboxExitActionCreateSendsAZeroDelayByDefault(t *testing.T) {
	stopBody := `{"id":"` + exitActionID + `","pid":7,"action":"stop","delay_seconds":0,"status":"armed","created_at":"2026-12-18T08:00:00Z"}`
	stdout, _, err := runCLI(t, []string{"sandbox", "exit-action", "create", settingsSandboxID, "--pid", "7", "--action", "stop"}, []expectedRequest{
		sandboxDetailRequest(),
		{method: http.MethodPost, path: exitActionURL, status: 201, bodyJSON: `{"pid":7,"action":"stop","delay_seconds":0}`, response: stopBody},
	})
	require.NoError(t, err)
	out := requireJSONStdout(t, stdout)
	require.Equal(t, float64(7), out["pid"])
	require.Equal(t, "stop", out["action"])
	require.Equal(t, float64(0), out["delay_seconds"])
}

func TestSandboxExitActionRefusesAnUnrepresentableDelay(t *testing.T) {
	for _, delay := range []string{"-1", "9223372036854775807"} {
		body := `{"id":"` + exitActionID + `","pid":7,"action":"stop","delay_seconds":` + delay + `,"status":"armed","created_at":null}`
		stdout, _, err := runCLIWithOutput(t, "table", []string{"sandbox", "exit-action", "get", settingsSandboxID}, []expectedRequest{
			sandboxDetailRequest(),
			{method: http.MethodGet, path: exitActionURL, status: 200, response: body, skipResponseContract: true},
		})
		require.Equal(t, cerr.ExitFailure, cerr.ExitCode(err), "%s: %v", delay, err)
		require.Empty(t, stdout, delay)
	}
}

func TestSandboxExitActionGetShowsTheAction(t *testing.T) {
	stdout, _, err := runCLIWithOutput(t, "table", []string{"sandbox", "exit-action", "get", settingsSandboxID}, []expectedRequest{
		sandboxDetailRequest(),
		{method: http.MethodGet, path: exitActionURL, status: 200, response: armedExitBody},
	})
	require.NoError(t, err)
	for _, want := range []string{"armed", exitActionID, "4242", "delete", "30s", "2026-12-18T08:00:00Z"} {
		require.Contains(t, stdout, want)
	}
}

func TestSandboxExitActionCancelSendsTheGivenID(t *testing.T) {
	stdout, _, err := runCLI(t, []string{"sandbox", "exit-action", "cancel", settingsSandboxID, "--if-match", " " + exitActionID + " "}, []expectedRequest{
		sandboxDetailRequest(),
		{method: http.MethodDelete, path: exitActionURL, status: 204, check: func(t *testing.T, r *http.Request, _ []byte) {
			require.Equal(t, exitActionID, r.Header.Get("If-Match"))
		}},
	})
	require.NoError(t, err)
	out := requireJSONStdout(t, stdout)
	require.Equal(t, true, out["cancelled"])
}

func TestSandboxExitActionCancelReadsTheCurrentIDWhenNoneIsGiven(t *testing.T) {
	_, _, err := runCLI(t, []string{"sandbox", "exit-action", "cancel", settingsSandboxID}, []expectedRequest{
		sandboxDetailRequest(),
		{method: http.MethodGet, path: exitActionURL, status: 200, response: armedExitBody},
		{method: http.MethodDelete, path: exitActionURL, status: 204, check: func(t *testing.T, r *http.Request, _ []byte) {
			require.Equal(t, exitActionID, r.Header.Get("If-Match"))
		}},
	})
	require.NoError(t, err)
}

func TestSandboxExitActionCancelWithNothingArmedIsNotFound(t *testing.T) {
	_, _, err := runCLI(t, []string{"sandbox", "exit-action", "cancel", settingsSandboxID}, []expectedRequest{
		sandboxDetailRequest(),
		{method: http.MethodGet, path: exitActionURL, status: 200, response: unsetExitBody},
	})
	require.Equal(t, cerr.ExitNotFound, cerr.ExitCode(err), "%v", err)
}

func TestSandboxExitActionStaleCancelIsReported(t *testing.T) {
	_, _, err := runCLI(t, []string{"sandbox", "exit-action", "cancel", settingsSandboxID, "--if-match", exitActionID}, []expectedRequest{
		sandboxDetailRequest(),
		{method: http.MethodDelete, path: exitActionURL, status: 412, response: `{"code":"STALE_PROCESS_EXIT_ACTION","message":"another process exit action is armed; read it for its id","source":"DAYTONA_API"}`},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "another process exit action is armed")
}

func TestSandboxExitActionRefusesBadInputBeforeAnyRequest(t *testing.T) {
	create := []string{"sandbox", "exit-action", "create", settingsSandboxID}
	for _, args := range [][]string{
		append(append([]string{}, create...), "--action", "delete"),
		append(append([]string{}, create...), "--pid", "1"),
		append(append([]string{}, create...), "--pid", "0", "--action", "delete"),
		append(append([]string{}, create...), "--pid", "2147483648", "--action", "delete"),
		append(append([]string{}, create...), "--pid", "1", "--action", "restart"),
		append(append([]string{}, create...), "--pid", "1", "--action", "delete", "--delay", "25h"),
		append(append([]string{}, create...), "--pid", "1", "--action", "delete", "--delay", "1.5s"),
		append(append([]string{}, create...), "--pid", "1", "--action", "delete", "--delay", "-1s"),
		{"sandbox", "exit-action", "cancel", settingsSandboxID, "--if-match", " "},
	} {
		_, _, err := runCLI(t, args, nil)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "%s: %v", strings.Join(args, " "), err)
	}
}
