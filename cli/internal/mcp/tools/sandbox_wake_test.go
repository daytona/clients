// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wakeRuntime serves a stopped sandbox whose start answers with a fenced 202,
// then the reads in order (the last one repeats).
func wakeRuntime(t *testing.T, initial, accepted string, reads []string, starts *atomic.Int32) *Runtime {
	t.Helper()
	return wakeRuntimeCounting(t, initial, accepted, reads, starts, new(atomic.Int32))
}

// wakeRuntimeCounting is wakeRuntime that counts the wait reads in served.
func wakeRuntimeCounting(t *testing.T, initial, accepted string, reads []string, starts, served *atomic.Int32) *Runtime {
	t.Helper()
	daemon := sandboxtest.New(t)
	var running atomic.Bool
	return sandboxRuntime(t, daemon, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case req.URL.Path == "/sandboxes/s1" && req.URL.Query().Get("wait") == "":
			current := initial
			if n := int(served.Load()); n > 0 {
				current = reads[min(n, len(reads))-1]
			}
			_, err := fmt.Fprintf(w, current, req.Host)
			assert.NoError(t, err)
		case req.URL.Path == "/sandboxes/s1":
			n := int(served.Add(1)) - 1
			read := reads[min(n, len(reads)-1)]
			running.Store(strings.Contains(read, `"status":"running"`))
			_, err := fmt.Fprintf(w, read, req.Host)
			assert.NoError(t, err)
		case req.URL.Path == "/sandboxes/s1/start" || req.URL.Path == "/sandboxes/s1/resume":
			assert.Equal(t, http.MethodPost, req.Method)
			starts.Add(1)
			w.WriteHeader(http.StatusAccepted)
			_, err := fmt.Fprint(w, accepted)
			assert.NoError(t, err)
		case strings.HasPrefix(req.URL.Path, "/proxy/s1/") && !running.Load():
			w.WriteHeader(http.StatusConflict)
			_, err := fmt.Fprint(w, `{"source":"DAYTONA_PROXY","code":"SANDBOX_NOT_RUNNING"}`)
			assert.NoError(t, err)
		default:
			return false
		}
		return true
	})
}

const wakeSandbox = `{"id":"s1","class":"linux","status":%q,"version":%d,"start_pending":%t%s,"toolbox_proxy_url":"http://%%s/proxy"}`

func wakeDetail(status string, version int64, pending bool, lastError string) string {
	extra := ""
	if lastError != "" {
		extra = `,"last_error":"` + lastError + `"`
	}
	return fmt.Sprintf(wakeSandbox, status, version, pending, extra)
}

func TestSandboxExecWake_ignoresReadsOlderThanTheFence(t *testing.T) {
	// Given: a read from before the start says it settled, but its version is
	// older than the 202's.
	var starts atomic.Int32
	runtime := wakeRuntime(t, wakeDetail("stopped", 3, false, ""),
		`{"id":"s1","status":"stopped","version":5,"start_pending":true}`,
		[]string{wakeDetail("stopped", 4, false, "QUEUE_TIMEOUT"), wakeDetail("running", 6, false, "")},
		&starts)
	client, definitions := sandboxTestClient(t, runtime)

	// When.
	result := callProject(t, client, definitions["sandbox_exec"], map[string]any{
		"sandbox": "s1", "command": "echo ready", "wait_seconds": 0,
	})

	// Then.
	require.False(t, result.IsError, sandboxText(result))
	require.Equal(t, int32(1), starts.Load())
	require.Contains(t, sandboxText(result), "process_id:")
}

func TestSandboxExecWake_reportsAQueueTimeout(t *testing.T) {
	// Given.
	var starts atomic.Int32
	runtime := wakeRuntime(t, wakeDetail("stopped", 3, false, ""),
		`{"id":"s1","status":"stopped","version":5,"start_pending":true}`,
		[]string{wakeDetail("stopped", 7, false, "QUEUE_TIMEOUT")},
		&starts)
	client, definitions := sandboxTestClient(t, runtime)

	// When.
	result := callProject(t, client, definitions["sandbox_exec"], map[string]any{
		"sandbox": "s1", "command": "echo ready", "wait_seconds": 0,
	})

	// Then.
	require.True(t, result.IsError)
	require.Equal(t, "SANDBOX_NOT_RUNNING", result.Meta["com.daytona/error_code"])
	require.Contains(t, sandboxText(result), "start of sandbox s1 timed out in the queue; the sandbox is stopped with its data")
	require.Equal(t, int32(1), starts.Load())
}

func TestSandboxExecWake_reportsAWakeThatEndedWithoutQueueTimeout(t *testing.T) {
	// Given.
	var starts atomic.Int32
	runtime := wakeRuntime(t, wakeDetail("stopped", 3, false, ""),
		`{"id":"s1","status":"stopped","version":5,"start_pending":true}`,
		[]string{wakeDetail("stopped", 7, false, "")},
		&starts)
	client, definitions := sandboxTestClient(t, runtime)

	// When.
	result := callProject(t, client, definitions["sandbox_exec"], map[string]any{
		"sandbox": "s1", "command": "echo ready", "wait_seconds": 0,
	})

	// Then.
	require.True(t, result.IsError)
	require.Equal(t, "SANDBOX_NOT_RUNNING", result.Meta["com.daytona/error_code"])
	require.Contains(t, sandboxText(result), "sandbox s1 is stopped; call the tool again")
}

func TestSandboxExecWake_waitsForAPendingStartWithoutStartingAgain(t *testing.T) {
	for _, tool := range []string{"sandbox_exec", "sandbox_process_list"} {
		t.Run(tool, func(t *testing.T) {
			// Given: a start accepted earlier is still waiting in the queue.
			var starts atomic.Int32
			runtime := wakeRuntime(t, wakeDetail("stopped", 5, true, ""), `{}`,
				[]string{wakeDetail("stopped", 5, true, ""), wakeDetail("running", 6, false, "")},
				&starts)
			client, definitions := sandboxTestClient(t, runtime)
			args := map[string]any{"sandbox": "s1"}
			if tool == "sandbox_exec" {
				args["command"], args["wait_seconds"] = "echo ready", 0
			}

			// When.
			result := callProject(t, client, definitions[tool], args)

			// Then.
			require.False(t, result.IsError, sandboxText(result))
			require.Zero(t, starts.Load())
		})
	}
}

func TestSandboxExecWake_toleratesAnEmptyAcceptedBody(t *testing.T) {
	// Given: an older server answers the start with no body and no version.
	var starts atomic.Int32
	runtime := wakeRuntime(t, `{"id":"s1","class":"linux","status":"stopped","toolbox_proxy_url":"http://%s/proxy"}`, ``,
		[]string{`{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"http://%s/proxy"}`},
		&starts)
	client, definitions := sandboxTestClient(t, runtime)

	// When.
	result := callProject(t, client, definitions["sandbox_exec"], map[string]any{
		"sandbox": "s1", "command": "echo ready", "wait_seconds": 0,
	})

	// Then.
	require.False(t, result.IsError, sandboxText(result))
	require.Equal(t, int32(1), starts.Load())
}

func TestSandboxExecWake_fencesAPendingWakeInAnyStartingState(t *testing.T) {
	for _, status := range []string{"queued", "assigned", "booting", "resuming"} {
		t.Run(status, func(t *testing.T) {
			// Given: a wake already pending, then a read from before it that
			// says running.
			var starts, served atomic.Int32
			runtime := wakeRuntimeCounting(t, wakeDetail(status, 5, true, ""), `{}`,
				[]string{wakeDetail("running", 4, false, ""), wakeDetail("running", 6, false, "")},
				&starts, &served)
			client, definitions := sandboxTestClient(t, runtime)

			// When.
			result := callProject(t, client, definitions["sandbox_exec"], map[string]any{
				"sandbox": "s1", "command": "echo ready", "wait_seconds": 0,
			})

			// Then: the stale running read did not end the wait.
			require.False(t, result.IsError, sandboxText(result))
			require.Zero(t, starts.Load())
			require.GreaterOrEqual(t, served.Load(), int32(2))
		})
	}
}

func TestStillWaking_trustsOnlyAFencedRead(t *testing.T) {
	wake := &workload.Wake{Operation: "start", Fence: 5}

	// The snapshot taken before the start was sent does not settle it.
	before := gen.Sandbox{Status: "stopped", Version: new(int64(4)), StartPending: new(false)}
	require.ErrorContains(t, stillWaking("s1", before, wake), "sandbox s1 is still waiting to start; it will start when capacity frees up; call the tool again")
	// Neither does a read without a version.
	require.ErrorContains(t, stillWaking("s1", gen.Sandbox{Status: "stopped"}, wake), "still waiting to start")
	// A fenced read that is still pending is waiting too.
	pending := gen.Sandbox{Status: "stopped", Version: new(int64(5)), StartPending: new(true)}
	require.ErrorContains(t, stillWaking("s1", pending, wake), "still waiting to start")
	// A fenced read that is no longer pending is not.
	settled := gen.Sandbox{Status: "stopped", Version: new(int64(6)), StartPending: new(false)}
	err := stillWaking("s1", settled, wake)
	require.ErrorContains(t, err, "sandbox s1 is stopped; call the tool again")
	require.NotContains(t, err.Error(), "still waiting")
}

func TestWakeSettled_keepsTheOldRulesWithoutAFence(t *testing.T) {
	stopped := gen.Sandbox{Status: "stopped", Version: new(int64(7)), StartPending: new(false), LastError: new(gen.QUEUETIMEOUT)}

	require.NoError(t, wakeSettled("s1", stopped, nil))
	require.Error(t, wakeSettled("s1", stopped, &workload.Wake{Operation: "start", Fence: 5}))
	stopped.StartPending = nil
	require.NoError(t, wakeSettled("s1", stopped, &workload.Wake{Operation: "start", Fence: 5}))
}

func TestStillWaking_namesThePendingWake(t *testing.T) {
	pending := gen.Sandbox{Status: "paused", StartPending: new(true)}

	err := stillWaking("s1", pending, &workload.Wake{Operation: "resume", Fence: 5})
	require.ErrorContains(t, err, "sandbox s1 is still waiting to resume; it will resume when capacity frees up; call the tool again")
	err = stillWaking("s1", pending, nil)
	require.ErrorContains(t, err, "sandbox s1 is paused; call the tool again")
	require.False(t, strings.Contains(err.Error(), "capacity"))
}

func TestSandboxExecWake_aResumeThatTimesOutKeepsItsMemory(t *testing.T) {
	// Given.
	var resumes atomic.Int32
	runtime := wakeRuntime(t, wakeDetail("paused", 3, false, ""),
		`{"id":"s1","status":"paused","version":5,"start_pending":true}`,
		[]string{wakeDetail("paused", 7, false, "QUEUE_TIMEOUT")},
		&resumes)
	client, definitions := sandboxTestClient(t, runtime)

	// When.
	result := callProject(t, client, definitions["sandbox_exec"], map[string]any{
		"sandbox": "s1", "command": "echo ready", "wait_seconds": 0,
	})

	// Then.
	require.True(t, result.IsError)
	require.Contains(t, sandboxText(result), "resume of sandbox s1 timed out in the queue; the sandbox is paused with its memory and data; call the tool again later to resume it")
	require.Equal(t, int32(1), resumes.Load())
}

func TestResumeQuery_keepsHoldsShortAndTheLastReadUnheld(t *testing.T) {
	require.Equal(t, "5000", resumeQuery(t.Context()).Get("timeout_ms"))

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	held, err := strconv.Atoi(resumeQuery(ctx).Get("timeout_ms"))
	require.NoError(t, err)
	require.Greater(t, held, 1000)
	require.LessOrEqual(t, held, 2000)

	ctx, cancel = context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	require.Nil(t, resumeQuery(ctx))
}

func TestSandboxExecWake_pollsSlowerWhileTheStartIsPending(t *testing.T) {
	// Given: one read that is still pending, then running.
	var starts atomic.Int32
	runtime := wakeRuntime(t, wakeDetail("stopped", 3, false, ""),
		`{"id":"s1","status":"stopped","version":5,"start_pending":true}`,
		[]string{wakeDetail("stopped", 6, true, ""), wakeDetail("running", 7, false, "")},
		&starts)
	client, definitions := sandboxTestClient(t, runtime)
	began := time.Now()

	// When.
	result := callProject(t, client, definitions["sandbox_exec"], map[string]any{
		"sandbox": "s1", "command": "echo ready", "wait_seconds": 0,
	})

	// Then: the pending read was followed by a pause of at least a second.
	require.False(t, result.IsError, sandboxText(result))
	require.GreaterOrEqual(t, time.Since(began), pendingPollIntervals[0])
}
