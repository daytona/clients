// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/daytona/clients/cli/internal/cerr"
	toolboxclient "github.com/daytona/clients/cli/internal/toolbox"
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

// restartAccepted is the answer of a server from before the version fence
// (no version): the restart keeps its step rules.
func restartAccepted() expectedRequest {
	return expectedRequest{method: http.MethodPost, path: "/sandboxes/" + restartID + "/restart", status: 202, response: `{"status":"stopping","id":"` + restartID + `"}`, skipResponseContract: true}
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

// A GPU sandbox that runs in a virtual machine reboots in place: the API
// answers the restart with running once the old guest went down, the sandbox
// stays running throughout, and the wait ends once its toolbox answers again.

func inPlaceAccepted() toolboxExpectedRequest {
	return toolboxExpectedRequest{method: http.MethodPost, path: "/sandboxes/" + restartID + "/restart", status: 202, auth: true, response: `{"status":"running","id":"` + restartID + `","version":4,"start_pending":false}`}
}

func inPlaceResolve() toolboxExpectedRequest {
	return toolboxExpectedRequest{method: http.MethodGet, path: "/sandboxes/" + restartID, status: 200, auth: true, response: toolboxSandboxDetailFixture(restartID, "linux", "running")}
}

func versionProbe(status int, code string) toolboxExpectedRequest {
	probe := toolboxExpectedRequest{method: http.MethodGet, path: "/test-tools/" + restartID + "/version", status: status, auth: true}
	if status == http.StatusOK {
		probe.response = `{"version":"1.2.3"}`
	} else {
		probe.response = `{"code":"` + code + `","message":"proxy says no","source":"DAYTONA_PROXY"}`
	}
	return probe
}

func TestSandboxRestart_inPlaceWaitsUntilTheToolboxAnswers(t *testing.T) {
	stdout, _, err := runToolboxCLI(t, []string{"sandbox", "restart", restartID}, []toolboxExpectedRequest{
		inPlaceResolve(),
		inPlaceAccepted(),
		versionProbe(http.StatusBadGateway, "BAD_GATEWAY"),
		versionProbe(http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE"),
		versionProbe(http.StatusOK, ""),
		inPlaceResolve(),
	})
	require.NoError(t, err)
	require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
}

func TestSandboxRestart_inPlaceRetriesATransientFinalRead(t *testing.T) {
	stdout, _, err := runToolboxCLI(t, []string{"sandbox", "restart", restartID}, []toolboxExpectedRequest{
		inPlaceResolve(),
		inPlaceAccepted(),
		versionProbe(http.StatusOK, ""),
		{method: http.MethodGet, path: "/sandboxes/" + restartID, status: http.StatusServiceUnavailable, auth: true,
			response: `{"code":"SERVICE_UNAVAILABLE","message":"try again"}`},
		inPlaceResolve(),
	})
	require.NoError(t, err)
	require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
}

func TestSandboxRestart_inPlaceTimesOutWhileTheToolboxIsDown(t *testing.T) {
	expected := []toolboxExpectedRequest{inPlaceResolve(), inPlaceAccepted()}
	// 0, 0.5 s and 1 s into a 1.5 s budget; the next would be due at 2 s.
	for range 3 {
		expected = append(expected, versionProbe(http.StatusBadGateway, "BAD_GATEWAY"))
	}
	_, _, err := runToolboxCLI(t, []string{"sandbox", "restart", restartID, "--timeout", "1500ms"}, expected)
	require.Error(t, err)
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
	require.ErrorContains(t, err, "waiting for the sandbox's toolbox to answer")
	var daemon *toolboxclient.DaemonError
	require.ErrorAs(t, err, &daemon)
	require.Equal(t, http.StatusBadGateway, daemon.Status)
}

// A reboot that failed leaves the sandbox failed, and the toolbox proxy then
// answers SANDBOX_START_FAILED; SANDBOX_NOT_RUNNING is the answer for a
// sandbox that is not running.
func TestSandboxRestart_inPlaceRebootThatFailedIsAConflict(t *testing.T) {
	for _, code := range []string{"SANDBOX_START_FAILED", "SANDBOX_NOT_RUNNING"} {
		t.Run(code, func(t *testing.T) {
			failed := strings.Replace(toolboxSandboxDetailFixture(restartID, "linux", "failed"), `"status":"failed"`, `"status":"failed","error":"the guest did not boot"`, 1)
			_, _, err := runToolboxCLI(t, []string{"sandbox", "restart", restartID}, []toolboxExpectedRequest{
				inPlaceResolve(),
				inPlaceAccepted(),
				versionProbe(http.StatusBadGateway, "BAD_GATEWAY"),
				versionProbe(http.StatusConflict, code),
				{method: http.MethodGet, path: "/sandboxes/" + restartID, status: 200, auth: true, response: failed},
			})
			require.Error(t, err)
			require.Equal(t, cerr.ExitConflict, cerr.ExitCode(err))
			require.ErrorContains(t, err, "sandbox "+restartID+" reached failed, not running: the guest did not boot")
		})
	}
}

// staleInPlaceRead is a read of the sandbox from before a reboot accepted at
// version 4.
func staleInPlaceRead() toolboxExpectedRequest {
	stale := strings.Replace(toolboxSandboxDetailFixture(restartID, "linux", "booting"), `"status":"booting"`, `"status":"booting","version":2`, 1)
	return toolboxExpectedRequest{method: http.MethodGet, path: "/sandboxes/" + restartID, status: 200, auth: true, response: stale}
}

func TestSandboxRestart_inPlaceReadFromBeforeTheFenceProbesAgain(t *testing.T) {
	// Given a probe answered SANDBOX_NOT_RUNNING, a read from before the
	// reboot, then a toolbox that answers.
	stdout, _, err := runToolboxCLI(t, []string{"sandbox", "restart", restartID}, []toolboxExpectedRequest{
		inPlaceResolve(),
		inPlaceAccepted(),
		versionProbe(http.StatusConflict, "SANDBOX_NOT_RUNNING"),
		staleInPlaceRead(),
		versionProbe(http.StatusOK, ""),
		inPlaceResolve(),
	})
	// Then the stale read decided nothing: the toolbox was probed again.
	require.NoError(t, err)
	require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
}

func TestSandboxRestart_inPlaceReadsFromBeforeTheFenceTimeOutWithTheProbeError(t *testing.T) {
	// Given probes answered SANDBOX_NOT_RUNNING and reads from before the
	// reboot until --timeout runs out.
	expected := []toolboxExpectedRequest{inPlaceResolve(), inPlaceAccepted()}
	for range 3 {
		expected = append(expected, versionProbe(http.StatusConflict, "SANDBOX_NOT_RUNNING"), staleInPlaceRead())
	}
	// When
	_, _, err := runToolboxCLI(t, []string{"sandbox", "restart", restartID, "--timeout", "1200ms"}, expected)
	// Then it times out with the probe's answer, not the stale status.
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
	require.NotContains(t, err.Error(), "reached booting")
	var daemon *toolboxclient.DaemonError
	require.ErrorAs(t, err, &daemon)
	require.Equal(t, "SANDBOX_NOT_RUNNING", daemon.Code)
}

func TestSandboxRestart_inPlaceProbeThatHangsAfterAStaleReadTimesOutWithTheToolboxAnswer(t *testing.T) {
	// Given a probe answered SANDBOX_NOT_RUNNING, a read from before the
	// reboot, then a probe that hangs past --timeout.
	hang := versionProbe(http.StatusOK, "")
	hang.check = func(_ *testing.T, r *http.Request, _ []byte) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}
	// When
	_, _, err := runToolboxCLI(t, []string{"sandbox", "restart", restartID, "--timeout", "2s"}, []toolboxExpectedRequest{
		inPlaceResolve(),
		inPlaceAccepted(),
		versionProbe(http.StatusConflict, "SANDBOX_NOT_RUNNING"),
		staleInPlaceRead(),
		hang,
	})
	// Then the timeout names --timeout and carries the toolbox's answer.
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
	require.ErrorContains(t, err, "timed out after 2s waiting for the sandbox's toolbox to answer")
	var daemon *toolboxclient.DaemonError
	require.ErrorAs(t, err, &daemon)
	require.Equal(t, "SANDBOX_NOT_RUNNING", daemon.Code)
}

func TestSandboxRestart_inPlaceStartFailedTheAPIStillRunsKeepsTheToolboxError(t *testing.T) {
	_, _, err := runToolboxCLI(t, []string{"sandbox", "restart", restartID}, []toolboxExpectedRequest{
		inPlaceResolve(),
		inPlaceAccepted(),
		versionProbe(http.StatusConflict, "SANDBOX_START_FAILED"),
		inPlaceResolve(),
	})
	require.Error(t, err)
	var daemon *toolboxclient.DaemonError
	require.ErrorAs(t, err, &daemon)
	require.Equal(t, "SANDBOX_START_FAILED", daemon.Code)
}

// The read after the toolbox answered shares --timeout: a read that stalls
// past it times out instead of outliving the budget.
func TestSandboxRestart_inPlaceFinalReadIsBoundedByTheTimeout(t *testing.T) {
	stalled := inPlaceResolve()
	stalled.check = func(*testing.T, *http.Request, []byte) { time.Sleep(1500 * time.Millisecond) }
	_, _, err := runToolboxCLI(t, []string{"sandbox", "restart", restartID, "--timeout", "1s"}, []toolboxExpectedRequest{
		inPlaceResolve(),
		inPlaceAccepted(),
		versionProbe(http.StatusOK, ""),
		stalled,
	})
	require.Error(t, err)
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
	require.ErrorContains(t, err, "reading sandbox "+restartID+" after its restart")
}

func TestSandboxRestart_inPlaceFinalReadThatKeepsFailingTimesOutWithTheFailure(t *testing.T) {
	// Given a rebooted toolbox that answers, and reads of the sandbox
	// refused with 503, without a hint, until --timeout.
	unavailable := toolboxExpectedRequest{method: http.MethodGet, path: "/sandboxes/" + restartID, status: http.StatusServiceUnavailable, auth: true,
		response: `{"code":"SERVICE_UNAVAILABLE","message":"try again"}`}
	// When
	_, _, err := runToolboxCLI(t, []string{"sandbox", "restart", restartID, "--timeout", "1500ms"}, []toolboxExpectedRequest{
		inPlaceResolve(),
		inPlaceAccepted(),
		versionProbe(http.StatusOK, ""),
		unavailable,
		unavailable,
	})
	// Then it times out (exit 8) carrying the refusal.
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
	require.ErrorContains(t, err, "the last read failed")
	require.ErrorContains(t, err, "503")
}

func TestSandboxRestart_anAnswerWithoutAStatusIsRefused(t *testing.T) {
	for name, body := range map[string]string{
		"missing": `{"id":"` + restartID + `"}`,
		"null":    `{"id":"` + restartID + `","status":null}`,
		"number":  `{"id":"` + restartID + `","status":3}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := runCLI(t, []string{"sandbox", "restart", restartID}, []expectedRequest{
				{method: http.MethodGet, path: "/sandboxes/" + restartID, status: 200, response: sandboxDetailFixture(restartID, "linux", "running")},
				{method: http.MethodPost, path: "/sandboxes/" + restartID + "/restart", status: 202, response: body, skipResponseContract: true},
			})
			require.Error(t, err)
			require.Equal(t, cerr.ExitFailure, cerr.ExitCode(err))
			if name != "number" {
				// A number is already refused when the answer is decoded.
				require.ErrorContains(t, err, "the restart response has no status")
			}
		})
	}
}

func TestSandboxRestart_inPlaceOtherToolboxRefusalsReturnAtOnce(t *testing.T) {
	_, _, err := runToolboxCLI(t, []string{"sandbox", "restart", restartID}, []toolboxExpectedRequest{
		inPlaceResolve(),
		inPlaceAccepted(),
		versionProbe(http.StatusNotFound, "NOT_FOUND"),
	})
	require.Error(t, err)
	require.Equal(t, cerr.ExitNotFound, cerr.ExitCode(err))
}
