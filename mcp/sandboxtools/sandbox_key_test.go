// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func countingInfoDaemon(reads *atomic.Int32, workDir string) infoDaemon {
	return infoDaemon{quiet: true, read: func(context.Context, DoOptions) (*http.Response, error) {
		reads.Add(1)
		return infoResponse(`{"workDir":"` + workDir + `"}`), nil
	}}
}

func TestInfoCache_whenRouteDiffersKeepsSeparateEntries(t *testing.T) {
	// Given a sandbox read on one route
	var first, second atomic.Int32
	state := NewState(StateConfig{})
	before := state.sandboxInfo(t.Context(), Env{SandboxID: "sbx", Route: "https://a", Daemon: countingInfoDaemon(&first, "/a")})
	// When the same ID is read on another route
	after := state.sandboxInfo(t.Context(), Env{SandboxID: "sbx", Route: "https://b", Daemon: countingInfoDaemon(&second, "/b")})
	// Then the second read is its own
	require.Equal(t, "/a", before.directory)
	require.Equal(t, "/b", after.directory)
	require.EqualValues(t, 1, second.Load())
}

func TestForgetSandbox_dropsInfoUnderEveryRoute(t *testing.T) {
	// Given two cached routes of one sandbox and another sandbox
	var reads atomic.Int32
	daemon := countingInfoDaemon(&reads, "/app")
	state := NewState(StateConfig{})
	for _, env := range []Env{{SandboxID: "sbx", Route: "a"}, {SandboxID: "sbx", Route: "b"}, {SandboxID: "other", Route: "a"}} {
		env.Daemon = daemon
		state.sandboxInfo(t.Context(), env)
	}
	// When the sandbox is forgotten
	state.ForgetSandbox("sbx")
	// Then only the other sandbox's entry remains, and the next read is fresh
	require.Len(t, state.info, 1)
	state.sandboxInfo(t.Context(), Env{SandboxID: "sbx", Route: "a", Daemon: daemon})
	require.EqualValues(t, 4, reads.Load())
}

func TestForgetSandbox_dropsScheduledCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a cleanup that ran and a trailing one scheduled for the minute after
		st := NewState(StateConfig{})
		defer st.Close()
		env := Env{SandboxID: "sbx", Route: "a", Daemon: infoDaemon{quiet: true}}
		other := Env{SandboxID: "other", Route: "a", Daemon: infoDaemon{quiet: true}}
		var runs, otherRuns atomic.Int32
		cleanup := func(context.Context, DoOptions) error { runs.Add(1); return nil }
		otherCleanup := func(context.Context, DoOptions) error { otherRuns.Add(1); return nil }
		st.afterProcessCall(t.Context(), env, cleanup)
		st.afterProcessCall(t.Context(), other, otherCleanup)
		synctest.Wait()
		st.afterProcessCall(t.Context(), env, cleanup)
		st.afterProcessCall(t.Context(), other, otherCleanup)
		// When the sandbox is forgotten
		st.ForgetSandbox("sbx")
		timer := time.NewTimer(time.Minute)
		<-timer.C
		synctest.Wait()
		// Then its trailing cleanup does not run; the other sandbox's does
		require.EqualValues(t, 1, runs.Load())
		require.EqualValues(t, 2, otherRuns.Load())
		require.NotContains(t, st.cleanup.entries, sandboxKey{"sbx", "a"})
	})
}

func TestCleanup_whenRouteDiffersKeepsSeparateSchedules(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a cleanup that just ran for one route
		st := NewState(StateConfig{})
		defer st.Close()
		var first, second atomic.Int32
		st.afterProcessCall(t.Context(), Env{SandboxID: "sbx", Route: "a", Daemon: infoDaemon{quiet: true}},
			func(context.Context, DoOptions) error { first.Add(1); return nil })
		synctest.Wait()
		// When the same ID is called on another route
		st.afterProcessCall(t.Context(), Env{SandboxID: "sbx", Route: "b", Daemon: infoDaemon{quiet: true}},
			func(context.Context, DoOptions) error { second.Add(1); return nil })
		synctest.Wait()
		// Then that route's cleanup runs now, with its own callback
		require.EqualValues(t, 1, first.Load())
		require.EqualValues(t, 1, second.Load())
	})
}
