// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	apiinternal "github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/mgmt"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const queueID = "11111111-1111-1111-1111-111111111111"

// wakeAck is a start, resume or restart's 202 from a server with the version
// fence. Detail fixtures without a version are never fenced out.
func wakeAck(id string) string {
	return `{"status":"pending","id":"` + id + `","version":1,"start_pending":true}`
}

// versionedDetail is a sandbox read carrying a version and the given wake
// fields (each a `,"key":value` JSON fragment).
func versionedDetail(status string, version int, fields string) string {
	return strings.Replace(sandboxDetailFixture(queueID, "linux", status), `"status":"`+status+`"`,
		`"status":"`+status+`","version":`+strconv.Itoa(version)+fields, 1)
}

func wakeRead(status string, version int, fields string) expectedRequest {
	return expectedRequest{method: http.MethodGet, path: "/sandboxes/" + queueID, status: 200, response: versionedDetail(status, version, fields)}
}

// wakeStart is the resolve and the 202 of a wake of a sandbox resting in the
// status the verb starts from, fenced at version 5.
func wakeStart(verb string) []expectedRequest {
	resting := map[string]string{"start": "stopped", "resume": "paused", "restart": "running"}[verb]
	ack := `{"status":"pending","id":"` + queueID + `","version":5,"start_pending":true,"start_timeout_at":"2026-12-23T00:00:00Z"}`
	return []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + queueID, status: 200, response: sandboxDetailFixture(queueID, "linux", resting)},
		{method: http.MethodPost, path: "/sandboxes/" + queueID + "/" + verb, status: 202, response: ack},
	}
}

func TestSandboxWake_sendsQueueTimeout_onlyWhenGiven(t *testing.T) {
	for _, verb := range []string{"start", "resume", "restart"} {
		for _, tc := range []struct {
			name, flag, body string
		}{
			{"absent", "", ""},
			{"duration", "90s", `{"queue_timeout_seconds":90}`},
			{"max", "max", `{"queue_timeout_seconds":-1}`},
		} {
			t.Run(verb+"/"+tc.name, func(t *testing.T) {
				// Given
				args := []string{"sandbox", verb, queueID, "--no-wait"}
				if tc.flag != "" {
					args = append(args, "--queue-timeout", tc.flag)
				}
				requests := wakeStart(verb)
				requests[1].bodyJSON = tc.body
				if tc.body != "" {
					requests[1].contentType = "application/json"
				}
				requests = append(requests, wakeRead("queued", 6, `,"start_pending":true`))
				// When
				_, _, err := runCLI(t, args, requests)
				// Then: without the flag the POST carries no body (checked by the harness).
				require.NoError(t, err)
			})
		}
	}
}

func TestSandboxWake_rejectsQueueTimeout_beforeAnyRequest(t *testing.T) {
	for _, value := range []string{"0s", "-1", "1.5s", "soon"} {
		t.Run(value, func(t *testing.T) {
			// When
			_, _, err := runCLI(t, []string{"sandbox", "start", queueID, "--queue-timeout", value}, nil)
			// Then
			require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
		})
	}
	// Stop and pause have no queue.
	_, _, err := runCLI(t, []string{"sandbox", "stop", queueID, "--queue-timeout", "1m"}, nil)
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
}

// fastPendingPolls shortens the spacing of reads while a wake is pending.
func fastPendingPolls(t *testing.T) {
	t.Helper()
	saved := workload.PendingPollIntervals
	workload.PendingPollIntervals = []time.Duration{10 * time.Millisecond}
	t.Cleanup(func() { workload.PendingPollIntervals = saved })
}

func TestSandboxWake_ignoresReadsOlderThanTheFence(t *testing.T) {
	fastPendingPolls(t)
	for _, verb := range []string{"start", "resume", "restart"} {
		t.Run(verb, func(t *testing.T) {
			// Given: a stale read with the previous attempt's queue timeout,
			// a stale running (the restart's own start state), a pending
			// macOS-style stopped, then running.
			resting := map[string]string{"start": "stopped", "resume": "paused", "restart": "stopped"}[verb]
			requests := append(wakeStart(verb),
				wakeRead(resting, 3, `,"start_pending":false,"last_error":"QUEUE_TIMEOUT"`),
				wakeRead("running", 4, `,"start_pending":false`),
				wakeRead(resting, 6, `,"start_pending":true`),
				wakeRead("running", 7, `,"start_pending":false`),
			)
			// When
			stdout, _, err := runCLI(t, []string{"sandbox", verb, queueID}, requests)
			// Then
			require.NoError(t, err)
			require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
		})
	}
}

func TestSandboxWake_exitsTimeout_whenTheWakeTimesOutInTheQueue(t *testing.T) {
	for _, verb := range []string{"start", "resume", "restart"} {
		t.Run(verb, func(t *testing.T) {
			// Given
			rest := "stopped"
			if verb == "resume" {
				rest = "paused"
			}
			requests := append(wakeStart(verb),
				wakeRead("queued", 6, `,"start_pending":true`),
				wakeRead(rest, 7, `,"start_pending":false,"last_error":"QUEUE_TIMEOUT","error":"start was not placed in time"`),
			)
			// When
			stdout, _, err := runCLI(t, []string{"sandbox", verb, queueID}, requests)
			// Then
			require.Empty(t, stdout)
			require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
			require.EqualError(t, err, verb+" of sandbox "+queueID+" timed out in the queue; the sandbox is "+rest)
			hint := cerr.DetailsOf(err).Hint
			if verb == "resume" {
				require.Contains(t, hint, "the sandbox kept its memory and data; resume it again later with `daytona sandbox resume "+queueID+"` (a start would discard the memory)")
				require.NotContains(t, hint, "sandbox start")
			} else {
				require.Contains(t, hint, "start it again later with `daytona sandbox start "+queueID+"`")
			}
		})
	}
}

func TestSandboxWake_exitsConflict_whenTheWakeEndsWithoutQueueTimeout(t *testing.T) {
	// Given
	requests := append(wakeStart("start"),
		wakeRead("stopped", 6, `,"start_pending":false,"error":"boot failed"`),
	)
	// When
	_, _, err := runCLI(t, []string{"sandbox", "start", queueID}, requests)
	// Then
	require.Equal(t, cerr.ExitConflict, cerr.ExitCode(err))
	require.EqualError(t, err, "sandbox "+queueID+" reached stopped, not running: boot failed")
}

func TestSandboxWake_namesTheCancelCommand_whenTheLocalWaitRunsOut(t *testing.T) {
	// Given: the start stays pending past --timeout.
	requests := wakeStart("start")
	for range 8 {
		requests = append(requests, wakeRead("stopped", 6, `,"start_pending":true`))
	}
	// When
	_, _, err := runCLI(t, []string{"sandbox", "start", queueID, "--timeout", "300ms"}, requests)
	// Then
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
	require.EqualError(t, err, "sandbox "+queueID+" is still waiting to start; it will start when capacity frees up, or run 'daytona sandbox stop "+queueID+"' to cancel")
	require.Contains(t, cerr.DetailsOf(err).Hint, "2026-12-23T00:00:00Z")
}

func TestSandboxWake_keepsTheOldRules_withoutAFence(t *testing.T) {
	// Given: a server without the version answers a plain operation, and a
	// read that would be a queue timeout with a fence.
	requests := []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + queueID, status: 200, response: sandboxDetailFixture(queueID, "linux", "paused")},
		{method: http.MethodPost, path: "/sandboxes/" + queueID + "/resume", status: 202, response: `{"status":"pending","id":"` + queueID + `"}`, skipResponseContract: true},
		{method: http.MethodGet, path: "/sandboxes/" + queueID, status: 200, response: sandboxDetailFixture(queueID, "linux", "stopped")},
	}
	// When
	_, _, err := runCLI(t, []string{"sandbox", "resume", queueID}, requests)
	// Then: a resume that lands stopped is today's conflict.
	require.Equal(t, cerr.ExitConflict, cerr.ExitCode(err))
	require.ErrorContains(t, err, "reached stopped, not running")
}

func TestSandboxWake_retriesCapacityRefusals_withTheSameBody(t *testing.T) {
	for _, verb := range []string{"start", "resume"} {
		t.Run(verb, func(t *testing.T) {
			// Given: a refusal, then an acceptance whose fence ignores a stale
			// read that says the wake already timed out.
			rest := map[string]string{"start": "stopped", "resume": "paused"}[verb]
			requests := wakeStart(verb)
			accepted := requests[1]
			accepted.bodyJSON, accepted.contentType = `{"queue_timeout_seconds":60}`, "application/json"
			refused := expectedRequest{method: http.MethodPost, path: accepted.path, bodyJSON: accepted.bodyJSON, contentType: "application/json", status: 503,
				response: `{"code":"SERVICE_UNAVAILABLE","message":"no capacity","source":"DAYTONA_API"}`, headers: map[string]string{"Retry-After": "0"}}
			requests = []expectedRequest{requests[0], refused, accepted,
				wakeRead(rest, 4, `,"start_pending":false,"last_error":"QUEUE_TIMEOUT"`),
				wakeRead("running", 6, `,"start_pending":false`),
			}
			// When
			stdout, _, err := runCLIWithOptions(t, runCLIOptions{output: "json", contextTimeout: 5 * time.Second},
				[]string{"sandbox", verb, queueID, "--queue-timeout", "1m", "--timeout", "4s"}, requests)
			// Then
			require.NoError(t, err)
			require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
		})
	}
}

func TestSandboxWake_showsTheServersRetryHint_whenTheRetryGivesUp(t *testing.T) {
	for _, verb := range []string{"start", "resume"} {
		t.Run(verb, func(t *testing.T) {
			// Given: the refusal asks for a pause longer than the budget.
			requests := wakeStart(verb)[:1]
			requests = append(requests, expectedRequest{method: http.MethodPost, path: "/sandboxes/" + queueID + "/" + verb, status: 503,
				response: `{"code":"SERVICE_UNAVAILABLE","message":"no capacity","source":"DAYTONA_API"}`, headers: map[string]string{"Retry-After": "30"}})
			// When
			_, _, err := runCLI(t, []string{"sandbox", verb, queueID, "--timeout", "1s"}, requests)
			// Then
			require.Equal(t, cerr.ExitFailure, cerr.ExitCode(err))
			require.Equal(t, "SERVICE_UNAVAILABLE", cerr.DetailsOf(err).Code)
			require.Equal(t, "no capacity is free to "+verb+" the sandbox right now — retry in 30s", cerr.DetailsOf(err).Hint)
		})
	}
}

func TestSandboxResume_seesAQueueTimeout_thatTheServerHoldsBack(t *testing.T) {
	// Given: the server holds a wait for running for its whole timeout_ms and
	// does not release it when the resume settles back to paused.
	hold := func(t *testing.T, r *http.Request, _ []byte) {
		ms, err := strconv.Atoi(r.URL.Query().Get("timeout_ms"))
		assert.NoError(t, err)
		assert.LessOrEqual(t, ms, 5000)
		time.Sleep(time.Duration(ms) * time.Millisecond)
	}
	settled := wakeRead("paused", 7, `,"start_pending":false,"last_error":"QUEUE_TIMEOUT"`)
	settled.check = hold
	requests := append(wakeStart("resume"), settled)
	requests[1].bodyJSON, requests[1].contentType = `{"queue_timeout_seconds":1}`, "application/json"
	// When
	_, _, err := runCLIWithOptions(t, runCLIOptions{output: "json", contextTimeout: 6 * time.Second},
		[]string{"sandbox", "resume", queueID, "--queue-timeout", "1s", "--timeout", "3s"}, requests)
	// Then: the queue timeout is reported, not a wait that ran out.
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
	require.EqualError(t, err, "resume of sandbox "+queueID+" timed out in the queue; the sandbox is paused")
}

func TestSandboxStop_waitsForPaused_whenItCancelsAPendingResume(t *testing.T) {
	// Given: the stop answers that the sandbox stays paused.
	requests := []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + queueID, status: 200, response: versionedDetail("paused", 5, `,"start_pending":true`)},
		{method: http.MethodPost, path: "/sandboxes/" + queueID + "/stop", status: 202, response: `{"id":"` + queueID + `","status":"paused"}`},
		{method: http.MethodGet, path: "/sandboxes/" + queueID, status: 200, response: versionedDetail("paused", 6, `,"start_pending":false`), check: func(t *testing.T, r *http.Request, _ []byte) {
			assert.Equal(t, "paused", r.URL.Query().Get("wait"))
			assert.Empty(t, r.URL.Query().Get("wait_exact"))
		}},
	}
	// When
	stdout, stderr, err := runCLI(t, []string{"sandbox", "stop", queueID}, requests)
	// Then
	require.NoError(t, err)
	require.Equal(t, "paused", requireJSONStdout(t, stdout)["status"])
	require.Contains(t, stderr, "the stop cancelled the pending resume of sandbox "+queueID+"; it stays paused with its memory and data")
}

func createdThen(detail string) []expectedRequest {
	return []expectedRequest{
		{method: http.MethodPost, path: "/sandboxes", bodyJSON: `{}`, status: 202, response: ga2CreateAck},
		{method: http.MethodGet, path: "/regions", status: 200, response: regionsFixture()},
		{method: http.MethodGet, path: "/sandboxes/" + ga2SandboxID, status: 200, response: detail},
	}
}

func failedDetail(reason string) string {
	return strings.Replace(sandboxDetailFixture(ga2SandboxID, "linux", "failed"), `"status":"failed"`, `"status":"failed","error":"`+reason+`"`, 1)
}

func TestSandboxCreate_reportsCreateTimeouts(t *testing.T) {
	for _, tc := range []struct {
		reason, message string
		exit            int
	}{
		{"queue_timed_out", "create timed out in the queue (queue_timed_out); retry, or pass a longer --create-timeout", cerr.ExitTimeout},
		{"boot_timed_out", "sandbox did not finish booting before its create timeout (boot_timed_out)", cerr.ExitConflict},
		{"image_build_timed_out", "sandbox " + ga2SandboxID + " was created, but sandbox " + ga2SandboxID + " reached failed, not running: image_build_timed_out", cerr.ExitConflict},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			// When
			stdout, _, err := runCLI(t, []string{"sandbox", "create"}, createdThen(failedDetail(tc.reason)))
			// Then
			require.Empty(t, stdout)
			require.Equal(t, tc.exit, cerr.ExitCode(err))
			require.EqualError(t, err, tc.message)
			require.Contains(t, cerr.DetailsOf(err).Hint, "daytona sandbox get "+ga2SandboxID)
			if tc.reason == "queue_timed_out" {
				require.Contains(t, cerr.DetailsOf(err).Hint, "a retry with the same --name or --idempotency-key within an hour returns it again")
			}
		})
	}
}

func TestSandboxFork_reportsAQueueTimeout(t *testing.T) {
	// Given
	forkID := "33333333-3333-3333-3333-333333333333"
	failed := strings.Replace(sandboxDetailFixture(forkID, "linux", "failed"), `"status":"failed"`, `"status":"failed","error":"queue_timed_out"`, 1)
	requests := []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + queueID, status: 200, response: strings.Replace(sandboxDetailFixture(queueID, "linux", "running"), `"spot":false`, `"spot":false,"persistent":true`, 1)},
		{method: http.MethodPost, path: "/sandboxes/" + queueID + "/fork", bodyJSON: `{"create_timeout_seconds":30}`, status: 202,
			response: `{"id":"` + forkID + `","status":"pending","forked_from":"` + queueID + `","toolbox_proxy_url":"https://toolbox.example"}`},
		{method: http.MethodGet, path: "/sandboxes/" + forkID, status: 200, response: failed},
	}
	// When
	_, _, err := runCLI(t, []string{"sandbox", "fork", queueID, "--create-timeout", "30s"}, requests)
	// Then
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
	require.ErrorContains(t, err, "queue_timed_out")
	// A fork's retry mints a fresh key: the hint does not promise the same
	// fork back.
	hint := cerr.DetailsOf(err).Hint
	require.Equal(t, "the failed fork stays readable with `daytona sandbox get "+forkID+"`; delete it with `daytona sandbox delete "+forkID+
		"`. A retry forks anew, unless it passes the same --idempotency-key within an hour, which returns this fork again", hint)
	require.NotContains(t, hint, "--name")
}

func TestSandboxCreate_sendsCreateTimeout_onlyWhenGiven(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		body string
	}{
		{"absent", nil, `{}`},
		{"duration", []string{"--create-timeout", "30s"}, `{"create_timeout_seconds":30}`},
		{"max", []string{"--create-timeout", "max"}, `{"create_timeout_seconds":-1}`},
		{"earlier name", []string{"--create-ttl", "1h"}, `{"create_timeout_seconds":3600}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// When
			_, _, err := runCLI(t, append([]string{"sandbox", "create", "--no-wait"}, tc.args...), []expectedRequest{
				{method: http.MethodPost, path: "/sandboxes", bodyJSON: tc.body, status: 202, response: ga2CreateAck},
				{method: http.MethodGet, path: "/sandboxes/" + ga2SandboxID, status: 200, response: sandboxDetailFixture(ga2SandboxID, "linux", "queued")},
			})
			// Then
			require.NoError(t, err)
		})
	}
	for _, args := range [][]string{
		{"--create-timeout", "0s"},
		{"--create-timeout", "-1"},
		{"--create-timeout", "30s", "--create-ttl", "30s"},
	} {
		_, _, err := runCLI(t, append([]string{"sandbox", "create", "--no-wait"}, args...), nil)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), args)
	}
}

func TestSandboxCreateSurfaces_documentCreateTimeout(t *testing.T) {
	const created = "server default one day where the server keeps timed-out creates or converts the image on the Mac first, otherwise one hour"
	for command, serverDefault := range map[string]string{
		"create": created, "create-from-snapshot": created, "create-gpu": created, "create-macos": created,
		"fork": "server default one day, capped by the deployment",
	} {
		t.Run(command, func(t *testing.T) {
			// When
			help, _, err := runCLI(t, []string{"sandbox", command, "--help"}, nil)
			// Then
			require.NoError(t, err)
			require.Contains(t, help, "--create-timeout")
			require.Contains(t, help, serverDefault)
			require.NotContains(t, help, "--create-ttl")
		})
	}
}

func TestSandboxActions_documentQueueing(t *testing.T) {
	for verb, want := range map[string][]string{
		"start":   {"--queue-timeout", "server default one day, capped by the deployment", "`sandbox stop` cancels a pending start"},
		"resume":  {"--queue-timeout", "returns to paused with its data"},
		"restart": {"--queue-timeout", "`sandbox stop` cancels a pending restart"},
		"stop":    {"cancels a pending start, resume or restart", "keeps its data"},
		"delete":  {"cancels a queued or booting create", "deletes the sandbox and its data even while a start or resume is pending"},
	} {
		t.Run(verb, func(t *testing.T) {
			// When
			help, _, err := runCLI(t, []string{"sandbox", verb, "--help"}, nil)
			// Then
			require.NoError(t, err)
			flat := strings.Join(strings.Fields(help), " ")
			for _, text := range want {
				require.Contains(t, flat, text)
			}
		})
	}
}

func TestSandboxDetail_showsWakeFields_whenPresent(t *testing.T) {
	// Given
	detail := versionedDetail("stopped", 7, `,"start_pending":true,"start_timeout_at":"2026-12-23T00:00:00Z","last_error":"QUEUE_TIMEOUT"`)
	// When
	out, _, err := runCLIWithOutput(t, "table", []string{"sandbox", "get", queueID}, []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + queueID, status: 200, response: detail},
	})
	// Then
	require.NoError(t, err)
	for _, want := range []string{"start_pending", "true", "start_timeout_at", "2026-12-23T00:00:00Z", "last_error", "QUEUE_TIMEOUT"} {
		require.Contains(t, out, want)
	}
	// And an older server's detail shows none of them.
	kv := sandboxDetailKV(gen.Sandbox{Id: queueID, Status: "stopped"})
	for _, row := range kv {
		require.NotContains(t, []string{"start_pending", "start_timeout_at", "last_error"}, row[0])
	}
}

func TestImageDetail_showsQueueTiming_whenPresent(t *testing.T) {
	// Given
	wait := int64(42)
	started, err := time.Parse(time.RFC3339, "2026-12-22T10:00:42Z")
	require.NoError(t, err)
	// When
	kv := imageKV(gen.Image{Id: "img", Status: "building", BuildStartedAt: &started, QueueWaitSeconds: &wait})
	bare := imageKV(gen.Image{Id: "img", Status: "queued"})
	// Then
	require.Contains(t, kv, [2]string{"build_started_at", "2026-12-22T10:00:42Z"})
	require.Contains(t, kv, [2]string{"queue_wait_seconds", "42"})
	require.Contains(t, bare, [2]string{"status", "queued"})
	for _, row := range bare {
		require.NotContains(t, []string{"build_started_at", "queue_wait_seconds"}, row[0])
	}
}

func TestOrgLimits_showsQueuedApartFromConcurrent(t *testing.T) {
	// Given
	concurrent := int64(10)
	limits := &mgmt.OrgLimits{OrganizationLimits: gen.OrganizationLimits{Sandboxes: gen.SandboxLimits{
		Concurrent: gen.UsageLimit{Usage: 4, Limit: &concurrent},
		Queued:     gen.UsageLimit{Usage: 3},
	}}, Wire: map[string]any{"sandboxes": map[string]any{"queued": map[string]any{"usage": 3, "limit": nil}}}}
	// When
	rows := limitsKV(limits)
	limits.Wire = map[string]any{"sandboxes": map[string]any{}}
	older := limitsKV(limits)
	// Then: concurrent is never summed with queued, and a null limit is not "unlimited".
	require.Contains(t, rows, [2]string{"Concurrent sandboxes", "4 / 10"})
	require.Contains(t, rows, [2]string{"Queued sandboxes", "3 / -"})
	for _, row := range older {
		require.NotEqual(t, "Queued sandboxes", row[0])
	}
}

func TestImageCreate_sendsCreateTimeout_onlyWhenGiven(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		body string
	}{
		{"absent", nil, `{"name":"base","source":{"type":"registry","ref":"python:3.12"}}`},
		{"duration", []string{"--create-timeout", "2h"}, `{"name":"base","source":{"type":"registry","ref":"python:3.12"},"create_timeout_seconds":7200}`},
		{"max", []string{"--create-timeout", "max"}, `{"name":"base","source":{"type":"registry","ref":"python:3.12"},"create_timeout_seconds":-1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// When
			_, _, err := runCLI(t, append([]string{"image", "create", "base", "--ref", "python:3.12", "--no-wait"}, tc.args...), []expectedRequest{
				{method: http.MethodPost, path: "/images", bodyJSON: tc.body, status: 202, response: `{"id":"img_1","status":"queued"}`},
			})
			// Then
			require.NoError(t, err)
		})
	}
}

func TestImageCreate_rejectsAZeroCreateTimeout_beforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		name string
		file string
		args []string
		want string
	}{
		{"flag", "", []string{"--create-timeout", "0s"}, "must be greater than zero"},
		{"file zero", `{"create_timeout_seconds":0}`, nil, "create_timeout_seconds must be greater than zero, or -1 for the deployment's maximum (got 0)"},
		{"file negative", `{"create_timeout_seconds":-2}`, nil, "create_timeout_seconds must be greater than zero, or -1 for the deployment's maximum (got -2)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			args := append([]string{"image", "create", "base", "--ref", "python:3.12", "--no-wait"}, tc.args...)
			if tc.file != "" {
				bodyPath := filepath.Join(t.TempDir(), "image.json")
				require.NoError(t, os.WriteFile(bodyPath, []byte(tc.file), 0o600))
				args = append(args, "--file", bodyPath)
			}
			// When
			_, _, err := runCLI(t, args, nil)
			// Then
			require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestImageCreate_sendsTheFilesCreateTimeout(t *testing.T) {
	// Given
	bodyPath := filepath.Join(t.TempDir(), "image.json")
	require.NoError(t, os.WriteFile(bodyPath, []byte(`{"create_timeout_seconds":-1}`), 0o600))
	// When
	_, _, err := runCLI(t, []string{"image", "create", "base", "--ref", "python:3.12", "--no-wait", "--file", bodyPath}, []expectedRequest{
		{method: http.MethodPost, path: "/images", bodyJSON: `{"name":"base","source":{"type":"registry","ref":"python:3.12"},"create_timeout_seconds":-1}`, status: 202, response: `{"id":"img_1","status":"queued"}`},
	})
	// Then
	require.NoError(t, err)
}

func TestImageBuild_sendsCreateTimeoutAsAFormField(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  []string
		value string
	}{
		{"absent", nil, ""},
		{"duration", []string{"--create-timeout", "15m"}, "900"},
		{"max", []string{"--create-timeout", "max"}, "-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			contextPath := writeContextFile(t, []byte("tar-bytes"))
			// When
			_, _, err := runCLI(t, append([]string{"image", "build", "img", "--context", contextPath, "--no-wait"}, tc.args...), []expectedRequest{{
				method: http.MethodPost, path: "/images", contentType: "multipart/form-data", status: 202,
				response: `{"id":"11111111-1111-1111-1111-111111111111","status":"queued"}`,
				check: func(t *testing.T, r *http.Request, body []byte) {
					parts := readMultipartParts(t, r.Header.Get("Content-Type"), body)
					value, sent := parts["create_timeout_seconds"]
					assert.Equal(t, tc.value != "", sent)
					assert.Equal(t, tc.value, value)
				},
			}})
			// Then
			require.NoError(t, err)
		})
	}
}

func TestPostImageDirect_sendsCreateTimeout(t *testing.T) {
	// Given
	p := newDirectUploadPeer(t, 4)
	// When
	_, err := postImageMultipart(context.Background(), apiinternal.New(p.api.URL, "k", "test"),
		map[string]string{"name": "img", "create_timeout_seconds": "-1"}, "Dockerfile", writeContextFile(t, []byte("0123456789")))
	p.api.Close()
	p.storage.Close()
	// Then
	require.NoError(t, err)
	p.mu.Lock()
	defer p.mu.Unlock()
	require.Empty(t, p.violations)
	require.Equal(t, float64(-1), p.build["create_timeout_seconds"])
}

func TestImageWait_exitsTimeout_whenTheBuildTimesOutInTheQueue(t *testing.T) {
	// When
	_, _, err := runCLI(t, []string{"image", "create", "base", "--ref", "python:3.12"}, []expectedRequest{
		{method: http.MethodPost, path: "/images", bodyJSON: `{"name":"base","source":{"type":"registry","ref":"python:3.12"}}`, status: 202, response: `{"id":"img_1","status":"queued"}`},
		{method: http.MethodGet, path: "/images/img_1", status: 200, response: imageFixtureWith("queued", "")},
		{method: http.MethodGet, path: "/images/img_1", status: 200, response: imageFixtureWith("failed", "queue_timed_out")},
	})
	// Then
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
	require.EqualError(t, err, "image build timed out waiting for a builder (queue_timed_out)")
}

func imageFixtureWith(status, reason string) string {
	image := imageFixture("img_1", status)
	if reason != "" {
		image = strings.Replace(image, `"status":"`+status+`"`, `"status":"`+status+`","error":"`+reason+`"`, 1)
	}
	return image
}

func TestSandboxResume_whenThe202SaysVersion0_waitsAsForAnUnversionedWake(t *testing.T) {
	// Given a resume accepted at version 0, which names no fence.
	ack := `{"status":"pending","id":"` + queueID + `","version":0,"start_pending":true}`
	read := expectedRequest{method: http.MethodGet, path: "/sandboxes/" + queueID, status: 200,
		response: sandboxDetailFixture(queueID, "linux", "running"),
		check: func(t *testing.T, r *http.Request, _ []byte) {
			// Then the read is held for the whole budget, as for an older
			// server's 202, not for a fenced resume's few seconds.
			ms, err := strconv.Atoi(r.URL.Query().Get("timeout_ms"))
			assert.NoError(t, err)
			assert.Greater(t, ms, 5000)
		}}
	// When
	stdout, _, err := runCLI(t, []string{"sandbox", "resume", queueID, "--timeout", "10s"}, []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + queueID, status: 200, response: sandboxDetailFixture(queueID, "linux", "paused")},
		{method: http.MethodPost, path: "/sandboxes/" + queueID + "/resume", status: 202, response: ack},
		read,
	})
	require.NoError(t, err)
	require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
}

func TestSandboxStart_whenThe202SaysVersion0_stillWaitsOutThePendingStart(t *testing.T) {
	// Given a start accepted at version 0 with a start pending, which the
	// reads still show pending before it times out in the queue.
	ack := `{"status":"pending","id":"` + queueID + `","version":0,"start_pending":true,"start_timeout_at":"2026-12-23T00:00:00Z"}`
	requests := []expectedRequest{
		{method: http.MethodGet, path: "/sandboxes/" + queueID, status: 200, response: sandboxDetailFixture(queueID, "linux", "stopped")},
		{method: http.MethodPost, path: "/sandboxes/" + queueID + "/start", status: 202, response: ack},
		wakeRead("stopped", 0, `,"start_pending":true`),
		wakeRead("stopped", 0, `,"start_pending":false,"last_error":"QUEUE_TIMEOUT"`),
	}
	// When
	_, _, err := runCLIWithOptions(t, runCLIOptions{output: "json", contextTimeout: 10 * time.Second},
		[]string{"sandbox", "start", queueID, "--timeout", "8s"}, requests)
	// Then the pending read does not end the wait; the queue timeout does.
	require.Equal(t, cerr.ExitTimeout, cerr.ExitCode(err))
	require.EqualError(t, err, "start of sandbox "+queueID+" timed out in the queue; the sandbox is stopped")
}

func TestSandboxRestart_fencedEndsOnRunningPastTheFenceWithoutSeeingItStop(t *testing.T) {
	// Given: a restart fenced at 5 whose first read is refused, and which
	// has finished by the next.
	requests := append(wakeStart("restart"),
		expectedRequest{method: http.MethodGet, path: "/sandboxes/" + queueID, status: http.StatusServiceUnavailable, response: `{"code":"SERVICE_UNAVAILABLE","message":"try again"}`},
		wakeRead("running", 7, `,"start_pending":false`),
	)
	// When
	stdout, _, err := runCLI(t, []string{"sandbox", "restart", queueID, "--timeout", "10s"}, requests)
	// Then: running past the fence is the restarted sandbox.
	require.NoError(t, err)
	require.Equal(t, "running", requireJSONStdout(t, stdout)["status"])
}
