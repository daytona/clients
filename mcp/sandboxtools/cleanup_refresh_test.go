// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCleanupUsesLatestAccess_whenTrailingRunIsPending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		state := NewState(StateConfig{})
		defer state.Close()
		env := Env{SandboxID: "sandbox", Daemon: infoDaemon{quiet: false}}
		calls := make(chan string, 3)
		stale := func(context.Context, DoOptions) error { calls <- "stale"; return nil }
		state.afterProcessCall(t.Context(), env, stale)
		synctest.Wait()
		require.Equal(t, "stale", <-calls)
		env.Daemon = infoDaemon{quiet: true}
		state.afterProcessCall(t.Context(), env, stale)
		// When
		state.afterProcessCall(t.Context(), env, func(_ context.Context, opts DoOptions) error {
			if !opts.Quiet {
				t.Error("trailing cleanup must use quiet reads")
			}
			calls <- "fresh"
			return nil
		})
		timer := time.NewTimer(time.Minute)
		<-timer.C
		synctest.Wait()
		// Then
		require.Equal(t, "fresh", <-calls)
	})
}

func TestCleanupCancelsTrailingRun_whenLatestTransportIsNotQuiet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		state := NewState(StateConfig{})
		defer state.Close()
		env := Env{SandboxID: "sandbox", Daemon: infoDaemon{quiet: true}}
		calls := make(chan DoOptions, 3)
		cleanup := func(_ context.Context, opts DoOptions) error { calls <- opts; return nil }
		state.afterProcessCall(t.Context(), env, cleanup)
		synctest.Wait()
		require.True(t, (<-calls).Quiet)
		state.afterProcessCall(t.Context(), env, cleanup)
		// When
		env.Daemon = infoDaemon{quiet: false}
		state.afterProcessCall(t.Context(), env, cleanup)
		timer := time.NewTimer(time.Minute)
		<-timer.C
		synctest.Wait()
		// Then
		require.Empty(t, calls)
	})
}
