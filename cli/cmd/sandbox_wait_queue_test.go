// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/workload"
)

const queuedSandboxID = "22222222-2222-2222-2222-222222222222"

// queuedDetail is a sandbox detail at status and version with the wake
// fields in extra.
func queuedDetail(t *testing.T, status string, version int, extra map[string]any) string {
	t.Helper()
	var detail map[string]any
	require.NoError(t, json.Unmarshal([]byte(sandboxDetailFixture(queuedSandboxID, "linux", status)), &detail))
	detail["version"] = version
	for key, value := range extra {
		detail[key] = value
	}
	body, err := json.Marshal(detail)
	require.NoError(t, err)
	return string(body)
}

// runCLIAllRequests is runCLI for a command expected to fail: it also checks
// that every expected request was made.
func runCLIAllRequests(t *testing.T, args []string, expected []expectedRequest) (string, string, error) {
	t.Helper()
	return runCLIWithOptions(t, runCLIOptions{output: "json", allRequestsOnError: true}, args, expected)
}

func TestSandboxWait_runningWaitsForAStartPendingInTheQueue(t *testing.T) {
	// Given a start accepted elsewhere (`sandbox start --no-wait`) that waits
	// in the queue, then runs.
	pending := queuedDetail(t, "stopped", 5, map[string]any{"start_pending": true})
	path := "/sandboxes/" + queuedSandboxID
	// When
	stdout, _, err := runCLI(t, []string{"sandbox", "wait", queuedSandboxID, "--for", "running", "--timeout", "10s"}, []expectedRequest{
		{method: http.MethodGet, path: path, status: 200, response: pending},
		{method: http.MethodGet, path: path, status: 200, response: pending},
		{method: http.MethodGet, path: path, status: 200, response: queuedDetail(t, "running", 6, map[string]any{"start_pending": false})},
	})
	// Then
	require.NoError(t, err)
	require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
}

func TestSandboxWait_retriesATransientResolveRead(t *testing.T) {
	// Given a lookup answered 503 once.
	running := queuedDetail(t, "running", 6, nil)
	path := "/sandboxes/" + queuedSandboxID
	// When
	stdout, _, err := runCLI(t, []string{"sandbox", "wait", queuedSandboxID, "--for", "running", "--timeout", "10s"}, []expectedRequest{
		{method: http.MethodGet, path: path, status: http.StatusServiceUnavailable, response: `{"code":"SERVICE_UNAVAILABLE","message":"try again"}`},
		{method: http.MethodGet, path: path, status: 200, response: running},
		{method: http.MethodGet, path: path, status: 200, response: running},
	})
	// Then
	require.NoError(t, err)
	require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
}

func TestSandboxWait_runningWaitsThroughAQueuedRestartsStop(t *testing.T) {
	// Given a restart accepted elsewhere (`sandbox restart --no-wait`) whose
	// stop leg is under way with its start pending, then running.
	stopping := queuedDetail(t, "stopping", 5, map[string]any{"start_pending": true})
	path := "/sandboxes/" + queuedSandboxID
	// When
	stdout, _, err := runCLI(t, []string{"sandbox", "wait", queuedSandboxID, "--for", "running", "--timeout", "10s"}, []expectedRequest{
		{method: http.MethodGet, path: path, status: 200, response: stopping},
		{method: http.MethodGet, path: path, status: 200, response: stopping},
		{method: http.MethodGet, path: path, status: 200, response: queuedDetail(t, "running", 7, map[string]any{"start_pending": false})},
	})
	// Then stopping with a start pending is no conflict.
	require.NoError(t, err)
	require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
}

func TestSandboxWait_runningStillConflictsOnAStopWithNothingPending(t *testing.T) {
	// Given a sandbox stopping with no start pending.
	stopping := queuedDetail(t, "stopping", 5, map[string]any{"start_pending": false})
	path := "/sandboxes/" + queuedSandboxID
	// When
	_, _, err := runCLIAllRequests(t, []string{"sandbox", "wait", queuedSandboxID, "--for", "running", "--timeout", "10s"}, []expectedRequest{
		{method: http.MethodGet, path: path, status: 200, response: stopping},
		{method: http.MethodGet, path: path, status: 200, response: stopping},
	})
	// Then
	require.Equal(t, cerr.ExitConflict, cerr.ExitCode(err))
	require.ErrorContains(t, err, "reached stopping, not running")
}

func TestSandboxWait_runningEndsOnAQueueTimeoutWithExitCode8(t *testing.T) {
	for status, operation := range map[string]string{"stopped": "start", "paused": "resume"} {
		t.Run(status, func(t *testing.T) {
			// Given a wake the queue timed out.
			timedOut := queuedDetail(t, status, 7, map[string]any{"start_pending": false, "last_error": "QUEUE_TIMEOUT"})
			path := "/sandboxes/" + queuedSandboxID
			// When
			_, _, err := runCLIAllRequests(t, []string{"sandbox", "wait", queuedSandboxID, "--for", "running", "--timeout", "10s"}, []expectedRequest{
				{method: http.MethodGet, path: path, status: 200, response: timedOut},
			})
			// Then the lookup's read decides: no wait=running read is held on
			// a sandbox at rest.
			require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
			require.True(t, errors.Is(err, workload.ErrWakeTimedOut))
			require.ErrorContains(t, err, operation+" of sandbox "+queuedSandboxID+" timed out in the queue; the sandbox is "+status)
			require.Contains(t, cerr.DetailsOf(err).Hint, "daytona sandbox "+operation+" "+queuedSandboxID)
		})
	}
}

func TestSandboxWait_runningHoldsShortFromTheFirstReadWhenTheLookupShowsAPendingResume(t *testing.T) {
	// Given a lookup that shows a resume accepted elsewhere, pending in the queue.
	pending := queuedDetail(t, "paused", 6, map[string]any{"start_pending": true})
	path := "/sandboxes/" + queuedSandboxID
	shortHold := func(t *testing.T, r *http.Request, _ []byte) {
		held, err := strconv.Atoi(r.URL.Query().Get("timeout_ms"))
		assert.NoError(t, err)
		assert.LessOrEqual(t, held, 5000, "a pending resume's read holds at most 5 s")
	}
	// When
	stdout, _, err := runCLI(t, []string{"sandbox", "wait", queuedSandboxID, "--for", "running", "--timeout", "30s"}, []expectedRequest{
		{method: http.MethodGet, path: path, status: 200, response: pending},
		{method: http.MethodGet, path: path, status: 200, response: queuedDetail(t, "running", 7, map[string]any{"start_pending": false}), check: shortHold},
	})
	// Then the first wait read was already a short hold.
	require.NoError(t, err)
	require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
}

func TestSandboxWait_runningKeepsWaitingOnAPausedSandboxWithNoStartPending(t *testing.T) {
	// Given a paused sandbox no resume is pending for, resumed by someone
	// else during the wait.
	paused := queuedDetail(t, "paused", 7, map[string]any{"start_pending": false})
	path := "/sandboxes/" + queuedSandboxID
	// When
	stdout, _, err := runCLI(t, []string{"sandbox", "wait", queuedSandboxID, "--for", "running", "--timeout", "10s"}, []expectedRequest{
		{method: http.MethodGet, path: path, status: 200, response: paused},
		{method: http.MethodGet, path: path, status: 200, response: paused},
		{method: http.MethodGet, path: path, status: 200, response: queuedDetail(t, "running", 8, map[string]any{"start_pending": false})},
	})
	// Then paused is no conflict: the wait goes on until running.
	require.NoError(t, err)
	require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
}

func TestSandboxWait_runningStillConflictsOnASandboxAtRest(t *testing.T) {
	// Given a stopped sandbox no start is pending for.
	stopped := queuedDetail(t, "stopped", 7, map[string]any{"start_pending": false})
	path := "/sandboxes/" + queuedSandboxID
	// When
	_, _, err := runCLIAllRequests(t, []string{"sandbox", "wait", queuedSandboxID, "--for", "running", "--timeout", "10s"}, []expectedRequest{
		{method: http.MethodGet, path: path, status: 200, response: stopped},
		{method: http.MethodGet, path: path, status: 200, response: stopped},
	})
	// Then
	require.Equal(t, cerr.ExitConflict, cerr.ExitCode(err))
	require.ErrorContains(t, err, "reached stopped, not running")
}

const regionalSandboxID = "sbx_37EWfWxhwVEGTT5BcjfE2L-region-b"

func TestSandboxWait_retriesARegionLookupThatFailedOnce(t *testing.T) {
	// Given a region catalog answered 503 once.
	path := "/sandboxes/" + regionalSandboxID
	running := sandboxDetailFixture(regionalSandboxID, "linux", "running")
	// When
	stdout, _, err := runCLIWithOptions(t, runCLIOptions{contextTimeout: 10 * time.Second}, []string{"sandbox", "wait", regionalSandboxID, "--for", "running", "--timeout", "10s"}, []expectedRequest{
		{method: http.MethodGet, path: "/regions", status: http.StatusServiceUnavailable, response: `{"code":"SERVICE_UNAVAILABLE","message":"try again"}`},
		{method: http.MethodGet, path: "/regions", status: 200, response: regionsFixture()},
		{method: http.MethodGet, path: path, status: 200, response: running},
		{method: http.MethodGet, path: path, status: 200, response: running},
	})
	// Then the retry looked the catalog up again instead of keeping the failure.
	require.NoError(t, err)
	require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
}

func TestSandboxWait_boundsARegionLookupByItsTimeout(t *testing.T) {
	// Given a region catalog that does not answer.
	hang := func(_ *testing.T, r *http.Request, _ []byte) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}
	started := time.Now()
	// When
	_, _, err := runCLIAllRequests(t, []string{"sandbox", "wait", regionalSandboxID, "--for", "running", "--timeout", "300ms"}, []expectedRequest{
		{method: http.MethodGet, path: "/regions", status: 200, response: regionsFixture(), check: hang},
	})
	// Then the lookup ended at --timeout, as a timeout.
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
	require.Less(t, time.Since(started), 2*time.Second)
}

func TestSandboxWait_keepsTheRegionCatalogWhenItsSandboxReadIsRetried(t *testing.T) {
	// Given a region catalog that answered, and a sandbox read answered 503 once.
	path := "/sandboxes/" + regionalSandboxID
	running := sandboxDetailFixture(regionalSandboxID, "linux", "running")
	// When
	stdout, _, err := runCLIWithOptions(t, runCLIOptions{contextTimeout: 10 * time.Second}, []string{"sandbox", "wait", regionalSandboxID, "--for", "running", "--timeout", "10s"}, []expectedRequest{
		{method: http.MethodGet, path: "/regions", status: 200, response: regionsFixture()},
		{method: http.MethodGet, path: path, status: http.StatusServiceUnavailable, response: `{"code":"SERVICE_UNAVAILABLE","message":"try again"}`},
		{method: http.MethodGet, path: path, status: 200, response: running},
		{method: http.MethodGet, path: path, status: 200, response: running},
	})
	// Then the retry read the sandbox again without looking the catalog up again.
	require.NoError(t, err)
	require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
}

func TestSandboxWait_runningReportsACreateTimeout(t *testing.T) {
	for reason, code := range map[string]int{"queue_timed_out": cerr.ExitTimeout, "boot_timed_out": cerr.ExitConflict} {
		t.Run(reason, func(t *testing.T) {
			// Given a sandbox created with --no-wait that ended failed on its
			// create timeout.
			failed := queuedDetail(t, "failed", 4, map[string]any{"error": reason})
			path := "/sandboxes/" + queuedSandboxID
			// When
			_, _, err := runCLIAllRequests(t, []string{"sandbox", "wait", queuedSandboxID, "--for", "running", "--timeout", "10s"}, []expectedRequest{
				{method: http.MethodGet, path: path, status: 200, response: failed},
				{method: http.MethodGet, path: path, status: 200, response: failed},
			})
			// Then it is reported as the create's timeout, with its exit code.
			require.Equal(t, code, cerr.ExitCode(err))
			require.ErrorIs(t, err, workload.ErrCreateTimedOut)
			require.ErrorContains(t, err, reason)
		})
	}
}

func TestSandboxWait_aLookupThatKeepsFailingTimesOutWithTheFailure(t *testing.T) {
	// Given a lookup refused with 503, without a hint, until --timeout.
	path := "/sandboxes/" + queuedSandboxID
	unavailable := expectedRequest{method: http.MethodGet, path: path, status: http.StatusServiceUnavailable, response: `{"code":"SERVICE_UNAVAILABLE","message":"try again"}`}
	// When
	_, _, err := runCLIAllRequests(t, []string{"sandbox", "wait", queuedSandboxID, "--for", "running", "--timeout", "1500ms"}, []expectedRequest{unavailable, unavailable})
	// Then it is a wait's timeout, carrying the refusal.
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
	require.ErrorContains(t, err, "timed out after 1.5s waiting for the operation to finish; the last read failed")
	require.ErrorContains(t, err, "503")
}
