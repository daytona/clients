// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wakeFixture records what the fake API of a wake saw.
type wakeFixture struct {
	posts, served atomic.Int32
	mu            sync.Mutex
	holds         []string
}

func (f *wakeFixture) heldReads() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.holds...)
}

// wakeRuntimeWith serves a sandbox whose wake answers with accepted, then
// the reads in order (the last one repeats). Only a POST to endpoint (start
// or resume) is a wake; a POST to the other one fails the test.
func wakeRuntimeWith(t *testing.T, endpoint, initial, accepted string, reads []string) (*Runtime, *wakeFixture) {
	t.Helper()
	daemon := sandboxtest.New(t)
	fixture := &wakeFixture{}
	var running atomic.Bool
	return sandboxRuntime(t, daemon, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case req.URL.Path == "/sandboxes/s1" && req.URL.Query().Get("wait") == "":
			current := initial
			if n := int(fixture.served.Load()); n > 0 {
				current = reads[min(n, len(reads))-1]
			}
			_, err := fmt.Fprintf(w, current, req.Host)
			assert.NoError(t, err)
		case req.URL.Path == "/sandboxes/s1":
			fixture.mu.Lock()
			fixture.holds = append(fixture.holds, req.URL.Query().Get("timeout_ms"))
			fixture.mu.Unlock()
			n := int(fixture.served.Add(1)) - 1
			read := reads[min(n, len(reads)-1)]
			running.Store(strings.Contains(read, `"status":"running"`))
			_, err := fmt.Fprintf(w, read, req.Host)
			assert.NoError(t, err)
		case slices.Contains([]string{"start", "resume", "restart", "stop", "pause"}, strings.TrimPrefix(req.URL.Path, "/sandboxes/s1/")):
			assert.Equal(t, http.MethodPost, req.Method)
			assert.Equal(t, "/sandboxes/s1/"+endpoint, req.URL.Path, "the wake must use its own lifecycle endpoint")
			fixture.posts.Add(1)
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
	}), fixture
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
	runtime, fixture := wakeRuntimeWith(t, "start", wakeDetail("stopped", 3, false, ""),
		`{"id":"s1","status":"stopped","version":5,"start_pending":true}`,
		[]string{wakeDetail("stopped", 4, false, "QUEUE_TIMEOUT"), wakeDetail("running", 6, false, "")})
	client, definitions := sandboxTestClient(t, runtime)

	// When.
	result := callProject(t, client, definitions["sandbox_exec"], map[string]any{
		"sandbox": "s1", "command": "echo ready", "wait_seconds": 0,
	})

	// Then.
	require.False(t, result.IsError, sandboxText(result))
	require.Equal(t, int32(1), fixture.posts.Load())
	require.Contains(t, sandboxText(result), "process_id:")
}

func TestSandboxExecWake_reportsAQueueTimeout(t *testing.T) {
	// Given.
	runtime, fixture := wakeRuntimeWith(t, "start", wakeDetail("stopped", 3, false, ""),
		`{"id":"s1","status":"stopped","version":5,"start_pending":true}`,
		[]string{wakeDetail("stopped", 7, false, "QUEUE_TIMEOUT")})
	client, definitions := sandboxTestClient(t, runtime)

	// When.
	result := callProject(t, client, definitions["sandbox_exec"], map[string]any{
		"sandbox": "s1", "command": "echo ready", "wait_seconds": 0,
	})

	// Then.
	require.True(t, result.IsError)
	require.Equal(t, "SANDBOX_NOT_RUNNING", result.Meta["com.daytona/error_code"])
	require.Contains(t, sandboxText(result), "start of sandbox s1 timed out in the queue; the sandbox is stopped with its data")
	require.Equal(t, int32(1), fixture.posts.Load())
}

func TestSandboxExecWake_reportsAWakeThatEndedWithoutQueueTimeout(t *testing.T) {
	// Given.
	runtime, fixture := wakeRuntimeWith(t, "start", wakeDetail("stopped", 3, false, ""),
		`{"id":"s1","status":"stopped","version":5,"start_pending":true}`,
		[]string{wakeDetail("stopped", 7, false, "")})
	client, definitions := sandboxTestClient(t, runtime)

	// When.
	result := callProject(t, client, definitions["sandbox_exec"], map[string]any{
		"sandbox": "s1", "command": "echo ready", "wait_seconds": 0,
	})

	// Then.
	require.True(t, result.IsError)
	require.Equal(t, "SANDBOX_NOT_RUNNING", result.Meta["com.daytona/error_code"])
	require.Contains(t, sandboxText(result), "sandbox s1 is stopped; call the tool again")
	require.Equal(t, int32(1), fixture.posts.Load())
}

func TestSandboxExecWake_waitsForAPendingStartWithoutStartingAgain(t *testing.T) {
	for _, tool := range []string{"sandbox_exec", "sandbox_process_list"} {
		t.Run(tool, func(t *testing.T) {
			// Given: a start accepted earlier is still waiting in the queue.
			runtime, fixture := wakeRuntimeWith(t, "start", wakeDetail("stopped", 5, true, ""), `{}`,
				[]string{wakeDetail("stopped", 5, true, ""), wakeDetail("running", 6, false, "")})
			client, definitions := sandboxTestClient(t, runtime)
			args := map[string]any{"sandbox": "s1"}
			if tool == "sandbox_exec" {
				args["command"], args["wait_seconds"] = "echo ready", 0
			}

			// When.
			result := callProject(t, client, definitions[tool], args)

			// Then.
			require.False(t, result.IsError, sandboxText(result))
			require.Zero(t, fixture.posts.Load())
		})
	}
}

func TestSandboxExecWake_waitsForAPendingStartThatReportsNoVersion(t *testing.T) {
	const versionless = `{"id":"s1","class":"linux","status":"stopped","start_pending":%t%s,"toolbox_proxy_url":"http://%%s/proxy"}`
	pending := fmt.Sprintf(versionless, true, "")
	for name, tc := range map[string]struct {
		reads   []string
		settled string
	}{
		"it comes up":         {reads: []string{pending, `{"id":"s1","class":"linux","status":"running","start_pending":false,"toolbox_proxy_url":"http://%s/proxy"}`}},
		"it times out queued": {reads: []string{fmt.Sprintf(versionless, false, `,"last_error":"QUEUE_TIMEOUT"`)}, settled: "start of sandbox s1 timed out in the queue"},
		"it ends otherwise":   {reads: []string{fmt.Sprintf(versionless, false, "")}, settled: "sandbox s1 is stopped; call the tool again"},
	} {
		t.Run(name, func(t *testing.T) {
			// Given: a start waiting in the queue, on reads that carry
			// start_pending but no version.
			runtime, fixture := wakeRuntimeWith(t, "start", pending, `{}`, tc.reads)
			client, definitions := sandboxTestClient(t, runtime)

			// When.
			result := callProject(t, client, definitions["sandbox_exec"], map[string]any{
				"sandbox": "s1", "command": "echo ready", "wait_seconds": 0,
			})

			// Then: the start was waited for, never requested again.
			require.Zero(t, fixture.posts.Load())
			if tc.settled == "" {
				require.False(t, result.IsError, sandboxText(result))
				return
			}
			require.True(t, result.IsError)
			require.Contains(t, sandboxText(result), tc.settled)
		})
	}
}

func TestSandboxExecWake_toleratesAnEmptyAcceptedBody(t *testing.T) {
	// Given: an older server answers the start with no body and no version.
	runtime, fixture := wakeRuntimeWith(t, "start", `{"id":"s1","class":"linux","status":"stopped","toolbox_proxy_url":"http://%s/proxy"}`, ``,
		[]string{`{"id":"s1","class":"linux","status":"running","toolbox_proxy_url":"http://%s/proxy"}`})
	client, definitions := sandboxTestClient(t, runtime)

	// When.
	result := callProject(t, client, definitions["sandbox_exec"], map[string]any{
		"sandbox": "s1", "command": "echo ready", "wait_seconds": 0,
	})

	// Then.
	require.False(t, result.IsError, sandboxText(result))
	require.Equal(t, int32(1), fixture.posts.Load())
}

func TestSandboxExecWake_fencesAPendingWakeInAnyStartingState(t *testing.T) {
	for _, status := range []string{"queued", "assigned", "booting", "resuming"} {
		t.Run(status, func(t *testing.T) {
			// Given: a wake already pending, then a read from before it that
			// says running.
			runtime, fixture := wakeRuntimeWith(t, "start", wakeDetail(status, 5, true, ""), `{}`,
				[]string{wakeDetail("running", 4, false, ""), wakeDetail("running", 6, false, "")},
			)
			client, definitions := sandboxTestClient(t, runtime)

			// When.
			result := callProject(t, client, definitions["sandbox_exec"], map[string]any{
				"sandbox": "s1", "command": "echo ready", "wait_seconds": 0,
			})

			// Then: the stale running read did not end the wait.
			require.False(t, result.IsError, sandboxText(result))
			require.Zero(t, fixture.posts.Load())
			require.GreaterOrEqual(t, fixture.served.Load(), int32(2))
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
	runtime, fixture := wakeRuntimeWith(t, "resume", wakeDetail("paused", 3, false, ""),
		`{"id":"s1","status":"paused","version":5,"start_pending":true}`,
		[]string{wakeDetail("paused", 7, false, "QUEUE_TIMEOUT")},
	)
	client, definitions := sandboxTestClient(t, runtime)

	// When.
	result := callProject(t, client, definitions["sandbox_exec"], map[string]any{
		"sandbox": "s1", "command": "echo ready", "wait_seconds": 0,
	})

	// Then.
	require.True(t, result.IsError)
	require.Contains(t, sandboxText(result), "resume of sandbox s1 timed out in the queue; the sandbox is paused with its memory and data; call the tool again later to resume it")
	require.Equal(t, int32(1), fixture.posts.Load())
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

func TestWakeDelay_keepsTheReserveForTheUnheldReadOfAResume(t *testing.T) {
	resume, start := &workload.Wake{Operation: "resume", Fence: 5}, &workload.Wake{Operation: "start", Fence: 5}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		defer cancel()
		// A pause that would sleep into the last second stops where it begins.
		require.Equal(t, 500*time.Millisecond, wakeDelay(ctx, 1200*time.Millisecond, resume, true))
		require.Equal(t, 300*time.Millisecond, wakeDelay(ctx, 300*time.Millisecond, resume, true))
		// A start, or a wait with no wake, keeps its pace.
		require.Equal(t, 1200*time.Millisecond, wakeDelay(ctx, 1200*time.Millisecond, start, true))
		require.Equal(t, 1200*time.Millisecond, wakeDelay(ctx, 1200*time.Millisecond, nil, true))

		time.Sleep(800 * time.Millisecond)
		// Inside the reserve, a held read is followed at once by the unheld one,
		// and after the unheld one the pace stands.
		require.Zero(t, wakeDelay(ctx, 1200*time.Millisecond, resume, true))
		require.Equal(t, 1200*time.Millisecond, wakeDelay(ctx, 1200*time.Millisecond, resume, false))
	})
}

func TestSandboxExecWake_pollsSlowerWhileTheStartIsPending(t *testing.T) {
	// Given: one read that is still pending, then running.
	runtime, fixture := wakeRuntimeWith(t, "start", wakeDetail("stopped", 3, false, ""),
		`{"id":"s1","status":"stopped","version":5,"start_pending":true}`,
		[]string{wakeDetail("stopped", 6, true, ""), wakeDetail("running", 7, false, "")})
	client, definitions := sandboxTestClient(t, runtime)
	began := time.Now()

	// When.
	result := callProject(t, client, definitions["sandbox_exec"], map[string]any{
		"sandbox": "s1", "command": "echo ready", "wait_seconds": 0,
	})

	// Then: no read was held longer than the pending cadence, and the
	// pending reads were a second apart even though the server answered at
	// once.
	require.False(t, result.IsError, sandboxText(result))
	require.Equal(t, []string{"1000", "2000"}, fixture.heldReads())
	require.GreaterOrEqual(t, time.Since(began), workload.PendingPollIntervals[0])
	require.Equal(t, int32(1), fixture.posts.Load())
}
