// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCleanup_whenQuietReadsPermitTrailingRun(t *testing.T) {
	for _, quiet := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "quiet"}[quiet], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given
				st := NewState(StateConfig{})
				defer st.Close()
				env := Env{SandboxID: "sandbox", Daemon: infoDaemon{quiet: quiet}}
				var runs atomic.Int32
				cleanup := func(_ context.Context, opts DoOptions) error {
					if opts.Quiet != quiet {
						t.Error("cleanup changed quiet-read semantics")
					}
					runs.Add(1)
					return nil
				}
				st.afterProcessCall(t.Context(), env, cleanup)
				synctest.Wait()
				// When
				st.afterProcessCall(t.Context(), env, cleanup)
				timer := time.NewTimer(time.Minute)
				<-timer.C
				synctest.Wait()
				// Then
				want := int32(1)
				if quiet {
					want = 2
				}
				require.Equal(t, want, runs.Load())
			})
		})
	}
}

func TestCleanup_whenStateCloses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		st := NewState(StateConfig{})
		env := Env{Daemon: infoDaemon{quiet: true}}
		st.afterProcessCall(t.Context(), env, func(ctx context.Context, _ DoOptions) error {
			<-ctx.Done()
			return ctx.Err()
		})
		synctest.Wait()
		// When
		st.Close()
		// Then
		require.True(t, st.cleanup.closed)
	})
}

func TestImageSlots_whenResultIsStillInFlight(t *testing.T) {
	// Given
	st := NewState(StateConfig{})
	for range 8 {
		release, err := st.imageSlot(t.Context())
		require.NoError(t, err)
		t.Cleanup(release)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// When
	_, err := st.imageSlot(ctx)
	// Then
	var local *localError
	require.ErrorAs(t, err, &local)
	require.Equal(t, "SERVICE_UNAVAILABLE", local.code)
}

func TestCleanup_whenClockStartsAtZeroRunsFirstCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		state := NewState(StateConfig{Now: func() time.Time { return time.Time{} }})
		defer state.Close()
		var runs atomic.Int32
		env := Env{Daemon: infoDaemon{}}
		cleanup := func(context.Context, DoOptions) error { runs.Add(1); return nil }
		// When
		state.afterProcessCall(t.Context(), env, cleanup)
		synctest.Wait()
		// Then
		require.EqualValues(t, 1, runs.Load())
	})
}

func TestCleanup_whenCallbackPanicsContainsFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		var output bytes.Buffer
		state := NewState(StateConfig{Logger: slog.New(slog.NewJSONHandler(&output, nil))})
		defer state.Close()
		env := Env{SandboxID: "sandbox", Daemon: infoDaemon{}}
		// When
		state.afterProcessCall(t.Context(), env, func(context.Context, DoOptions) error { panic("guest data") })
		synctest.Wait()
		// Then
		var event struct {
			Reason    string `json:"reason"`
			SandboxID string `json:"sandbox_id"`
		}
		require.NoError(t, json.Unmarshal(output.Bytes(), &event))
		require.Equal(t, "panic", event.Reason)
		require.Equal(t, "sandbox", event.SandboxID)
		require.NotContains(t, output.String(), "guest data")
	})
}
