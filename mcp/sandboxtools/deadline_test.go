// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCallDeadline_whenProgressCanExtendWait(t *testing.T) {
	// Given
	cases := []struct {
		tool     string
		args     string
		progress bool
		want     time.Duration
	}{
		{"sandbox_exec", `{"wait_seconds":600}`, false, 45 * time.Second},
		{"sandbox_exec", `{"wait_seconds":600}`, true, 615 * time.Second},
		{"sandbox_process_logs", `{"wait_seconds":90}`, true, 105 * time.Second},
		{"sandbox_exec", `{"wait_seconds":600,"background":true}`, true, 45 * time.Second},
		{"sandbox_read_file", `{"wait_seconds":600}`, true, 45 * time.Second},
		{"sandbox_exec", `{"wait_seconds":-1}`, true, 45 * time.Second},
		{"sandbox_exec", `{"wait_seconds":120.0}`, true, 135 * time.Second},
		{"sandbox_process_logs", `{"wait_seconds":9e1}`, true, 105 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.tool+"/"+tc.args, func(t *testing.T) {
			// When
			deadline := CallDeadline(tc.tool, json.RawMessage(tc.args), tc.progress)
			// Then
			require.Equal(t, tc.want, deadline)
		})
	}
}

func TestWaitMilliseconds_whenReserveIsSpent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		// When
		milliseconds := waitMilliseconds(ctx, time.Minute)
		// Then
		require.EqualValues(t, 1, milliseconds, "zero means an unbounded daemon wait")
	})
}

func TestProgress_whenWaitEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		values := make(chan float64, 2)
		stop := startProgress(ctx, func(_ context.Context, progress float64, _ string) { values <- progress })
		// When
		clock := time.NewTimer(21 * time.Second)
		<-clock.C
		stop()
		// Then
		require.InDelta(t, 10.0, <-values, 0)
		require.InDelta(t, 20.0, <-values, 0)
		synctest.Wait()
		require.Empty(t, values)
	})
}
